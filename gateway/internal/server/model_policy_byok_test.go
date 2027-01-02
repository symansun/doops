package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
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

	// 8. Verify settings.json contains isolated providers for platform, userA, and userB simultaneously,
	//    and NEVER stores any real upstream API key on disk (loopback vault proxy only).
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	for _, secret := range []string{sharedCanary, userACanary, userBCanary} {
		if strings.Contains(string(rawSettings), secret) {
			t.Fatalf("real model API key leaked onto settings.json on disk")
		}
	}
	var parsedSettings struct {
		Model    string                    `json:"model"`
		Provider map[string]map[string]any `json:"provider"`
	}
	decodeJSON(rawSettings, &parsedSettings)
	prefixA := agentserver.PersonalModelProviderPrefix(userA.ID)
	prefixB := agentserver.PersonalModelProviderPrefix(userB.ID)
	if parsedSettings.Model != "openai/shared-gpt" {
		t.Fatalf("top-level target model was overwritten by BYOK: %q", parsedSettings.Model)
	}
	if parsedSettings.Provider["openai"] == nil || parsedSettings.Provider[prefixA+"openai"] == nil || parsedSettings.Provider[prefixB+"openai"] == nil {
		t.Fatalf("expected isolated provider slots in settings.json, got keys: %+v", parsedSettings.Provider)
	}

	// 9. Verify inspectDoagentModelChannelsForModel isolates user A's personal model cleanly.
	metaA := agentserver.InspectDoagentModelChannelsForModel(prefixA + "openai/user-a-model")
	if metaA.Status != "configured" || metaA.Model != "openai/user-a-model" || metaA.Provider != "openai" {
		t.Fatalf("personal metadata inspection failed: %+v", metaA)
	}

	// 10. Revoking User A's BYOK removes ONLY User A's slot (from settings.json and in-memory vault);
	//     platform & User B remain intact.
	f.http(t, tokA, http.MethodPost, "/v1/credentials/"+resA.ID+"/revoke", `{}`, http.StatusOK)
	rawAfterRevokeA, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json after user-a revoke: %v", err)
	}
	for _, secret := range []string{sharedCanary, userACanary, userBCanary} {
		if strings.Contains(string(rawAfterRevokeA), secret) {
			t.Fatalf("real model API key appeared in settings.json after user-a revoke")
		}
	}
	var parsedAfterA struct {
		Provider map[string]any `json:"provider"`
	}
	decodeJSON(rawAfterRevokeA, &parsedAfterA)
	if parsedAfterA.Provider[prefixA+"openai"] != nil {
		t.Fatalf("user-a provider slot survived revocation in settings.json")
	}
	if parsedAfterA.Provider["openai"] == nil || parsedAfterA.Provider[prefixB+"openai"] == nil {
		t.Fatalf("revoking user-a damaged platform or user-b provider slots: %+v", parsedAfterA.Provider)
	}
	if metaAfterRevokeA := agentserver.InspectDoagentModelChannelsForModel(prefixA + "openai/user-a-model"); metaAfterRevokeA.Status != "awaiting_model_provider" {
		t.Fatalf("expected user-a status awaiting_model_provider after revoke, got %+v", metaAfterRevokeA)
	}
	if metaBAfterRevokeA := agentserver.InspectDoagentModelChannelsForModel(prefixB + "openai/user-b-model"); metaBAfterRevokeA.Status != "configured" {
		t.Fatalf("expected user-b status configured after user-a revoke, got %+v", metaBAfterRevokeA)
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
	for _, secret := range []string{sharedCanary, userBCanary} {
		if strings.Contains(string(rawAfterPlatRevoke), secret) {
			t.Fatalf("real model API key appeared in settings.json after platform revoke")
		}
	}
	var parsedAfterPlat struct {
		Provider map[string]any `json:"provider"`
	}
	decodeJSON(rawAfterPlatRevoke, &parsedAfterPlat)
	if parsedAfterPlat.Provider["openai"] != nil {
		t.Fatalf("platform provider slot survived revocation")
	}
	if parsedAfterPlat.Provider[prefixB+"openai"] == nil {
		t.Fatalf("revoking platform model damaged user-b BYOK slot")
	}
	if metaBAfterPlat := agentserver.InspectDoagentModelChannelsForModel(prefixB + "openai/user-b-model"); metaBAfterPlat.Status != "configured" {
		t.Fatalf("expected user-b BYOK still configured after platform revoke, got %+v", metaBAfterPlat)
	}
	// Default target channel inspection now reports awaiting_model_provider (User C cannot ride on User B's BYOK!).
	targetStatus := agentserver.InspectDoagentModelChannels()
	if targetStatus.Status != "awaiting_model_provider" {
		t.Fatalf("expected target status awaiting_model_provider when only BYOK exists, got %+v", targetStatus)
	}

	// 13. Non-admin GET /v1/model-policy exposes only non-secret summary.
	nonAdminPolicy := f.http(t, tokB, http.MethodGet, "/v1/model-policy", "", http.StatusOK)
	if strings.Contains(string(nonAdminPolicy), "shared_credential_id") || strings.Contains(string(nonAdminPolicy), "shared_credential_name") || strings.Contains(string(nonAdminPolicy), userBCanary) {
		t.Fatalf("non-admin /v1/model-policy leaked admin id/name or secret: %s", string(nonAdminPolicy))
	}
}

// Given a target with a healthy platform model, User C's healthy personal BYOK,
// and User B's personal BYOK whose upstream delivery now fails,
// When Agent pre-warm runs and Users A, C, and B invoke doops_agent_prompt,
// Then pre-warm delivers healthy slots without failing on User B, User A and
// User C succeed, and only User B receives the clear model delivery error.
func TestAgentPromptIsolatesPerUserModelDelivery(t *testing.T) {
	f, settingsPath := modelLifecycleSetup(t, nil)

	userA, err := f.store.CreateUser("iso-user-a")
	if err != nil {
		t.Fatalf("create user-a: %v", err)
	}
	userB, err := f.store.CreateUser("iso-user-b")
	if err != nil {
		t.Fatalf("create user-b: %v", err)
	}
	userC, err := f.store.CreateUser("iso-user-c")
	if err != nil {
		t.Fatalf("create user-c: %v", err)
	}
	for _, uid := range []string{userA.ID, userB.ID, userC.ID} {
		f.http(t, f.admin, http.MethodPost, "/v1/admin/grants",
			`{"user_id":"`+uid+`","cluster":"dev","instance":"local"}`, http.StatusOK)
	}
	tokA, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: userA.ID, Name: "iso-tok-a"})
	if err != nil {
		t.Fatalf("token-a: %v", err)
	}
	tokB, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: userB.ID, Name: "iso-tok-b"})
	if err != nil {
		t.Fatalf("token-b: %v", err)
	}
	tokC, err := f.store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: userC.ID, Name: "iso-tok-c"})
	if err != nil {
		t.Fatalf("token-c: %v", err)
	}

	const sharedCanary = "sk-synth-iso-shared-1111"
	const userBCanary = "sk-synth-iso-user-b-2222"
	const userCCanary = "sk-synth-iso-user-c-3333"

	decodeJSON := func(raw []byte, dst any) {
		t.Helper()
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatalf("unmarshal %s: %v", string(raw), err)
		}
	}

	// Platform model bound to dev/local.
	var platRes CredentialResource
	decodeJSON(f.http(t, f.admin, http.MethodPost, "/v1/credentials",
		`{"name":"iso-platform-model","scope":"platform","type":"modelProvider"}`, http.StatusOK), &platRes)
	var platVer CredentialVersion
	decodeJSON(f.http(t, f.admin, http.MethodPut, "/v1/credentials/"+platRes.ID+"/payload",
		`{"model":"openai/platform-gpt","provider":{"openai":{"options":{"apiKey":"`+sharedCanary+`","baseURL":"https://models.example.test/v1"}}}}`,
		http.StatusOK), &platVer)
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/grants",
		`{"scope":{"cluster":"dev","instance":"local","namespace":"default"}}`, http.StatusOK)
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/verify",
		modelVerifyBody(platVer.ID, "dev", "local"), http.StatusOK)
	f.http(t, f.admin, http.MethodPost, "/v1/credentials/"+platRes.ID+"/promote",
		`{"version_id":"`+platVer.ID+`"}`, http.StatusOK)

	bindPersonal := func(tok CreatedToken, name, model, canary string) {
		t.Helper()
		var res CredentialResource
		decodeJSON(f.http(t, tok, http.MethodPost, "/v1/credentials",
			`{"name":"`+name+`","scope":"personal","type":"modelProvider"}`, http.StatusOK), &res)
		var ver CredentialVersion
		decodeJSON(f.http(t, tok, http.MethodPut, "/v1/credentials/"+res.ID+"/payload",
			`{"model":"`+model+`","provider":{"openai":{"options":{"apiKey":"`+canary+`","baseURL":"https://byok.example.test/v1"}}}}`,
			http.StatusOK), &ver)
		f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/grants",
			`{"scope":{"cluster":"dev","instance":"local","namespace":"default"}}`, http.StatusOK)
		f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/verify",
			modelVerifyBody(ver.ID, "dev", "local"), http.StatusOK)
		f.http(t, tok, http.MethodPost, "/v1/credentials/"+res.ID+"/promote",
			`{"version_id":"`+ver.ID+`"}`, http.StatusOK)
	}
	bindPersonal(tokB, "iso-user-b-byok", "openai/user-b-broken", userBCanary)
	bindPersonal(tokC, "iso-user-c-byok", "openai/user-c-healthy", userCCanary)

	// Simulate User B's personal BYOK failing on delivery (e.g. rotated/invalid upstream key).
	agentserver.ProbeModelProvider = func(_ context.Context, mp agentserver.ModelProviderPayload) error {
		if mp.Model == "openai/user-b-broken" {
			return errors.New("model_auth_failed")
		}
		return nil
	}

	// Clear cached slots on Agent as if the Agent just reconnected fresh.
	agent := f.hub.registry.Get("dev", "local")
	if agent == nil {
		t.Fatal("dev/local agent missing")
	}
	clearAllSlots := func() {
		agent.stateMu.Lock()
		agent.deliveredModels = nil
		agent.modelVersionID = ""
		agent.stateMu.Unlock()
	}
	clearAllSlots()

	// 1. Agent connect pre-warm must deliver platform + User C healthy BYOK and
	//    must NOT return an error or block healthy slots because User B failed.
	if cat := f.hub.deliverModelProvider(context.Background(), "dev", "local"); cat != "" {
		t.Fatalf("pre-warm deliverModelProvider failed due to single user BYOK: category=%q", cat)
	}
	if agent.deliveredModelSlotVersion("target") == "" {
		t.Fatal("expected platform target slot to be delivered during pre-warm")
	}
	if agent.deliveredModelSlotVersion("user:"+userC.ID) == "" {
		t.Fatal("expected User C healthy personal BYOK slot to be delivered during pre-warm")
	}
	if agent.deliveredModelSlotVersion("user:"+userB.ID) != "" {
		t.Fatal("expected User B failing personal BYOK slot not to be cached as delivered")
	}

	// Clear slots again so each user's doops_agent_prompt call exercises
	// ensureEffectiveModelDelivered on demand.
	clearAllSlots()

	// 2. User A (uses platform model) calls doops_agent_prompt -> succeeds even though User B is broken.
	clientA := f.client(t, tokA)
	lifecycleSend(t, clientA, 10, "doops_agent_prompt", "iso-sess-a", map[string]any{"mode": "metadata"})
	respA := readK8SFunctionalResponse(t, clientA, 10)
	if respA["error"] != nil {
		t.Fatalf("User A (platform model) blocked by User B's broken BYOK: %#v", respA)
	}
	if agent.deliveredModelSlotVersion("target") == "" {
		t.Fatal("User A prompt did not deliver target slot")
	}
	if agent.deliveredModelSlotVersion("user:"+userC.ID) != "" {
		t.Fatal("User A prompt must not eagerly deliver unrelated User C BYOK slot")
	}

	// 3. User C (uses own healthy personal BYOK) calls doops_agent_prompt -> succeeds.
	clientC := f.client(t, tokC)
	lifecycleSend(t, clientC, 11, "doops_agent_prompt", "iso-sess-c", map[string]any{"mode": "metadata"})
	respC := readK8SFunctionalResponse(t, clientC, 11)
	if respC["error"] != nil {
		t.Fatalf("User C (healthy BYOK) blocked by User B's broken BYOK: %#v", respC)
	}
	if agent.deliveredModelSlotVersion("user:"+userC.ID) == "" {
		t.Fatal("User C prompt did not deliver User C personal slot")
	}

	// 4. User B (uses broken personal BYOK) calls doops_agent_prompt -> receives clear error category, no secret leak.
	clientB := f.client(t, tokB)
	lifecycleSend(t, clientB, 12, "doops_agent_prompt", "iso-sess-b", map[string]any{"mode": "metadata"})
	respB := readK8SFunctionalResponse(t, clientB, 12)
	rpcErr, _ := respB["error"].(map[string]any)
	if rpcErr == nil || rpcErr["code"] != float64(-32603) || rpcErr["message"] != "model_auth_failed" {
		t.Fatalf("expected User B to receive clear model_auth_failed error, got %#v", respB)
	}
	if encoded, _ := json.Marshal(respB); strings.Contains(string(encoded), userBCanary) {
		t.Fatal("User B error response leaked personal BYOK canary")
	}
	if _, err := os.Stat(settingsPath); err != nil {
		t.Fatalf("settings.json missing: %v", err)
	}
}
