package server

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControlPlaneAIPlanAndExecuteRemoveWebsiteEndToEnd(t *testing.T) {
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	operator := f.user(t, "ops-reader", ScopeGrant{Cluster: "cluster-a", Instance: "admin"})
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "cluster-a", Instance: "admin"}); err != nil {
		t.Fatal(err)
	}

	// Seed a business system with 2 websites (including https://legacy.example.edu/) and 1 deployment (server-recorded verified_at).
	active := true
	createBody, _ := json.Marshal(businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "SYS-PORTAL",
			Name:    "示例门户系统",
			Owner:   "ops",
			Active:  &active,
			Deployments: []inventoryBusinessDeployment{
				{Cluster: "cluster-a", Instance: "admin", Namespace: "portal", Application: "portal-web"},
			},
			Websites: []inventoryBusinessWebsite{
				{Name: "遗留旧站", Scheme: "https", Domain: "legacy.example.edu", Path: "/", Cluster: "cluster-a", Instance: "admin"},
				{Name: "主门户", Scheme: "https", Domain: "portal.example.edu", Path: "/", Cluster: "cluster-a", Instance: "admin"},
			},
		},
	})
	f.http(t, f.admin, http.MethodPost, "/v1/assets/systems", string(createBody), http.StatusOK)

	// Unauthenticated callers fail closed with 401.
	f.http(t, CreatedToken{}, http.MethodPost, "/v1/control-plane/ai/plan", `{"message":"删掉"}`, http.StatusUnauthorized)
	f.http(t, CreatedToken{}, http.MethodPost, "/v1/control-plane/ai/execute", `{"action":"business_system.remove_website"}`, http.StatusUnauthorized)

	planReqBody, _ := json.Marshal(controlPlaneAIPlanRequest{
		Message: "这个不要了，删除这个资产",
		Finding: &controlPlaneAIFindingContext{
			Source:    "inspection_check",
			SkillSlug: "inspect-app-web",
			Cluster:   "cluster-a",
			Instance:  "admin",
			CheckID:   "app.http.2",
			CheckName: "HTTP 探活 https://legacy.example.edu/",
			Status:    "critical",
			Detail:    "HTTP Error 488",
		},
	})

	// Non-admin user receives a plan marked permitted=false and cannot execute (403).
	opPlanRaw := f.http(t, operator, http.MethodPost, "/v1/control-plane/ai/plan", string(planReqBody), http.StatusOK)
	var opPlanResp controlPlaneAIPlanResponse
	if err := json.Unmarshal(opPlanRaw, &opPlanResp); err != nil {
		t.Fatalf("decode operator plan: %v (%s)", err, opPlanRaw)
	}
	if !opPlanResp.OK || len(opPlanResp.Plans) != 1 || opPlanResp.Plans[0].Permitted || opPlanResp.Plans[0].PermissionReason == "" {
		t.Fatalf("expected non-admin plan with permitted=false, got %+v", opPlanResp)
	}
	execOpBody, _ := json.Marshal(controlPlaneAIExecuteRequest{
		Action:           opPlanResp.Plans[0].Action,
		ExpectedRevision: opPlanResp.Plans[0].ExpectedRevision,
		Params:           opPlanResp.Plans[0].Params,
	})
	f.http(t, operator, http.MethodPost, "/v1/control-plane/ai/execute", string(execOpBody), http.StatusForbidden)

	// Admin plans the removal: deterministic verifier attaches expected_revision=1, impact, retest hint, permitted=true.
	adminPlanRaw := f.http(t, f.admin, http.MethodPost, "/v1/control-plane/ai/plan", string(planReqBody), http.StatusOK)
	var adminPlanResp controlPlaneAIPlanResponse
	if err := json.Unmarshal(adminPlanRaw, &adminPlanResp); err != nil {
		t.Fatalf("decode admin plan: %v", err)
	}
	if !adminPlanResp.OK || len(adminPlanResp.Plans) != 1 {
		t.Fatalf("expected 1 verified plan, got %+v", adminPlanResp)
	}
	plan := adminPlanResp.Plans[0]
	if plan.Action != cpActionSystemRemoveWebsite || !plan.Permitted || plan.ExpectedRevision == nil || *plan.ExpectedRevision != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if plan.RetestHint == nil || plan.RetestHint.Skill != "inspect-app-web" || plan.RetestHint.Cluster != "cluster-a" || plan.RetestHint.Instance != "admin" {
		t.Fatalf("expected inspect-app-web retest hint, got %+v", plan.RetestHint)
	}

	// Executing with a stale expected_revision fails closed with 409 revision_conflict.
	staleRev := int64(99)
	staleBody, _ := json.Marshal(controlPlaneAIExecuteRequest{
		Action:           plan.Action,
		ExpectedRevision: &staleRev,
		Params:           plan.Params,
	})
	f.http(t, f.admin, http.MethodPost, "/v1/control-plane/ai/execute", string(staleBody), http.StatusConflict)

	// Executing with the verified expected_revision removes ONLY legacy.example.edu and preserves deployment verified_at + sibling website.
	execBody, _ := json.Marshal(controlPlaneAIExecuteRequest{
		Action:           plan.Action,
		ExpectedRevision: plan.ExpectedRevision,
		Params:           plan.Params,
	})
	execRaw := f.http(t, f.admin, http.MethodPost, "/v1/control-plane/ai/execute", string(execBody), http.StatusOK)
	var execResp controlPlaneAIExecuteResponse
	if err := json.Unmarshal(execRaw, &execResp); err != nil {
		t.Fatalf("decode execute response: %v", err)
	}
	if !execResp.OK || !execResp.Verified || execResp.Revision == nil || *execResp.Revision != 2 {
		t.Fatalf("unexpected execute response: %+v", execResp)
	}

	// Read back /v1/assets/systems directly to prove website removed, sibling website kept, and deployment preserved.
	sysRaw := f.http(t, f.admin, http.MethodGet, "/v1/assets/systems", "", http.StatusOK)
	var sysResp struct {
		Systems []inventoryBusinessSystem `json:"systems"`
	}
	if err := json.Unmarshal(sysRaw, &sysResp); err != nil || len(sysResp.Systems) != 1 {
		t.Fatalf("unexpected systems after execute: %s", sysRaw)
	}
	gotSys := sysResp.Systems[0]
	if len(gotSys.Websites) != 1 || gotSys.Websites[0].Domain != "portal.example.edu" {
		t.Fatalf("expected only portal.example.edu remaining, got %+v", gotSys.Websites)
	}
	if len(gotSys.Deployments) != 1 || gotSys.Deployments[0].VerifiedAt == "" {
		t.Fatalf("expected deployment & verified_at preserved, got %+v", gotSys.Deployments)
	}

	// High-risk/unsupported control-plane actions are always rejected with 400.
	for _, badAction := range []string{"credential.delete", "admin.user.delete", "admin.grant.create"} {
		badBody, _ := json.Marshal(controlPlaneAIExecuteRequest{Action: badAction, Params: map[string]any{}})
		res := f.http(t, f.admin, http.MethodPost, "/v1/control-plane/ai/execute", string(badBody), http.StatusBadRequest)
		if !strings.Contains(string(res), "unsupported_control_plane_action") {
			t.Fatalf("expected unsupported_control_plane_action for %s, got %s", badAction, res)
		}
	}
}

func TestControlPlaneAILLMPlannerVerifiedAgainstLiveStore(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "synthetic-test-gateway-master-key-for-cp-ai-32bytes")
	// Mock OpenAI-compatible upstream transport (keeps strict HTTPS baseURL validation intact).
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{"finish_reason": "stop", "message": {"content": "{\"explanation\":\"将移除失效的测试站点。\",\"proposals\":[{\"action\":\"business_system.remove_website\",\"params\":{\"asset_id\":\"SYS-LLM\",\"url\":\"https://dead.example.edu/\"}}]}"}}],
			"usage": {"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165}
		}`))
	}))
	defer llmSrv.Close()

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(llmSrv.URL, "http://")
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "c1", Instance: "i1"}); err != nil {
		t.Fatal(err)
	}

	// Register a synthetic platform modelProvider credential pointing to an HTTPS endpoint routed to llmSrv.
	users, err := f.store.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	adminID := ""
	for _, u := range users {
		if u.IsAdmin {
			adminID = u.ID
			break
		}
	}
	if adminID == "" {
		t.Fatal("expected admin user in fixture")
	}
	credPayload := `{"model":"deepseek/deepseek-flash","provider":{"deepseek":{"options":{"apiKey":"synthetic-key","baseURL":"https://api.deepseek.com","kind":"openai"}}}}`
	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "test-llm",
		Scope:     CredentialScopePlatform,
		OwnerID:   adminID,
		Type:      agentserver.CredentialTypeModelProvider,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("create credential: %v", err)
	}
	ver, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      json.RawMessage(credPayload),
		CreatedBy:    adminID,
	})
	if err != nil {
		t.Fatalf("put credential version: %v", err)
	}
	grant, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: res.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "c1",
			Instance:  "i1",
			Namespace: "default",
			Use:       agentserver.CredentialUseModelProvider,
		},
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("grant credential: %v", err)
	}
	if err := f.store.RecordCredentialVerification(CredentialVerification{
		CredentialID: res.ID,
		VersionID:    ver.ID,
		GrantID:      grant.ID,
		Use:          agentserver.CredentialUseModelProvider,
		Status:       "verified",
		Evidence:     agentserver.CredentialMaterialization{Status: "verified"},
	}); err != nil {
		t.Fatalf("record verification: %v", err)
	}
	if err := f.store.PromoteCredentialVersion(res.ID, ver.ID, adminID); err != nil {
		t.Fatalf("promote credential: %v", err)
	}

	active := true
	sysBody, _ := json.Marshal(businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "SYS-LLM",
			Name:    "单站系统",
			Owner:   "ops",
			Active:  &active,
			Websites: []inventoryBusinessWebsite{
				{Name: "死站", Scheme: "https", Domain: "dead.example.edu", Path: "/", Cluster: "c1", Instance: "i1"},
			},
		},
	})
	f.http(t, f.admin, http.MethodPost, "/v1/assets/systems", string(sysBody), http.StatusOK)

	planBody, _ := json.Marshal(controlPlaneAIPlanRequest{
		Message: "请把死站去掉",
		Finding: &controlPlaneAIFindingContext{Cluster: "c1", Instance: "i1"},
	})
	planRaw := f.http(t, f.admin, http.MethodPost, "/v1/control-plane/ai/plan", string(planBody), http.StatusOK)
	var planResp controlPlaneAIPlanResponse
	if err := json.Unmarshal(planRaw, &planResp); err != nil {
		t.Fatalf("decode plan: %v (%s)", err, planRaw)
	}
	if !planResp.OK || planResp.Planner != "llm" || planResp.Model != "deepseek/deepseek-flash" {
		t.Fatalf("expected llm planner response, got %+v", planResp)
	}
	// Single-site system with 0 deployments yields 2 verified options: remove website only + optional delete whole system.
	if len(planResp.Plans) != 2 || planResp.Plans[0].Action != cpActionSystemRemoveWebsite || planResp.Plans[1].Action != cpActionSystemDelete {
		t.Fatalf("expected remove_website + optional system_delete plans for empty-after-remove system, got %+v", planResp.Plans)
	}
}
