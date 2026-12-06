package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminAgentInstanceCreateRequiresDigestAndKnownSkills(t *testing.T) {
	f := newAdminAuditFixture(t)
	body := map[string]any{
		"request_id":        "req-agent-1",
		"name":              "tenant-a-agent-1",
		"tenant_id":         "tenant-a",
		"cluster":           "tenant-a",
		"instance":          "agent-1",
		"namespace":         "doops-agents",
		"gateway_url":       "https://gateway.example.com",
		"image_repository":  "registry.example.com/doops-agent",
		"image_digest":      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"skill_profile":     "system-admin",
		"skill_slugs":       []string{"k8s", "security-baseline"},
		"kubeconfig_source": "serviceAccount",
	}
	response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	if response.Code != http.StatusOK {
		t.Fatalf("create: HTTP %d: %s", response.Code, response.Body.String())
	}
	body["request_id"] = "req-agent-2"
	body["image_digest"] = "latest"
	response = credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("floating digest: HTTP %d: %s", response.Code, response.Body.String())
	}
	body["request_id"] = "req-agent-3"
	body["image_digest"] = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	body["skill_slugs"] = []string{"unknown-skill"}
	response = credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown skill: HTTP %d: %s", response.Code, response.Body.String())
	}
	body["request_id"] = "req-agent-1"
	body["name"] = "tenant-a-agent-conflict"
	body["instance"] = "agent-conflict"
	body["image_digest"] = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	body["skill_slugs"] = []string{"k8s", "security-baseline"}
	response = credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	if response.Code != http.StatusConflict {
		t.Fatalf("same request id with different payload: HTTP %d: %s", response.Code, response.Body.String())
	}
}

func TestAdminAgentInstanceCreateIsIdempotent(t *testing.T) {
	f := newAdminAuditFixture(t)
	body := map[string]any{
		"request_id":        "req-agent-idempotent",
		"name":              "tenant-a-agent-idempotent",
		"tenant_id":         "tenant-a",
		"cluster":           "tenant-a",
		"instance":          "agent-idempotent",
		"namespace":         "doops-agents",
		"gateway_url":       "https://gateway.example.com",
		"image_repository":  "registry.example.com/doops-agent",
		"image_digest":      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"skill_profile":     "system-admin",
		"skill_slugs":       []string{"k8s"},
		"kubeconfig_source": "serviceAccount",
	}
	first := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	second := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("idempotent create statuses = %d, %d", first.Code, second.Code)
	}
	var firstPayload, secondPayload AgentInstance
	if err := json.Unmarshal(first.Body.Bytes(), &firstPayload); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &secondPayload); err != nil {
		t.Fatal(err)
	}
	if firstPayload.ID == "" || secondPayload.ID == "" {
		t.Fatalf("missing instance ids: %#v %#v", firstPayload, secondPayload)
	}
	if firstPayload.ID != secondPayload.ID {
		t.Fatalf("idempotent create ids = %s, %s", firstPayload.ID, secondPayload.ID)
	}
}

func TestAdminAgentSkillCatalogAndStrictCreateFields(t *testing.T) {
	f := newAdminAuditFixture(t)
	response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodGet, "/v1/admin/agent-skill-catalog", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("skill catalog: HTTP %d: %s", response.Code, response.Body.String())
	}
	var catalog struct {
		Profiles []string `json:"profiles"`
		Skills   []struct {
			Slug string `json:"slug"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Profiles) != 2 || len(catalog.Skills) == 0 {
		t.Fatalf("unexpected skill catalog: %#v", catalog)
	}
	strictBody := map[string]any{
		"request_id":        "req-agent-strict",
		"name":              "tenant-a-agent-strict",
		"tenant_id":         "tenant-a",
		"cluster":           "tenant-a",
		"instance":          "agent-strict",
		"namespace":         "doops-agents",
		"gateway_url":       "https://gateway.example.com",
		"image_repository":  "registry.example.com/doops-agent",
		"image_digest":      "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"skill_profile":     "system-admin",
		"skill_slugs":       []string{"k8s"},
		"kubeconfig_source": "serviceAccount",
		"enrollment_token":  "synthetic",
	}
	response = credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", strictBody)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown credential field: HTTP %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "synthetic") {
		t.Fatalf("credential value leaked in error: %s", response.Body.String())
	}
}

func TestAdminAgentInstanceAssignmentRequiresReadyAndGrantsTarget(t *testing.T) {
	f := newAdminAuditFixture(t)
	user, err := f.store.CreateUser("agent-user")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-assignment-1", Name: "tenant-a-agent-2", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-2", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"},
		CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/assignments", map[string]any{"user_id": user.ID})
	if response.Code != http.StatusConflict {
		t.Fatalf("not ready assignment: HTTP %d: %s", response.Code, response.Body.String())
	}
	for _, status := range []string{"provisioning", "waiting_for_agent", "verifying", "ready"} {
		if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, status, ""); err != nil {
			t.Fatalf("status %s: %v", status, err)
		}
	}
	response = credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/assignments", map[string]any{"user_id": user.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("assignment: HTTP %d: %s", response.Code, response.Body.String())
	}
	grants, err := f.store.ListGrants(user.ID)
	if err != nil || len(grants) != 1 || grants[0].Cluster != "tenant-a" || grants[0].Instance != "agent-2" {
		t.Fatalf("target grant = %#v, %v", grants, err)
	}
}

func TestAdminAgentInstanceAssignmentRespectsExistingWildcardGrant(t *testing.T) {
	f := newAdminAuditFixture(t)
	user, err := f.store.CreateUser("wildcard-user")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(user.ID, ScopeGrant{Cluster: "*", Instance: "*"}); err != nil {
		t.Fatal(err)
	}
	instance, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-wildcard-assignment", Name: "tenant-a-agent-wildcard", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-wildcard", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"}, CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"provisioning", "waiting_for_agent", "verifying", "ready"} {
		if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, status, ""); err != nil {
			t.Fatalf("status %s: %v", status, err)
		}
	}
	response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/assignments", map[string]any{"user_id": user.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("wildcard assignment: HTTP %d: %s", response.Code, response.Body.String())
	}
	assignments, err := f.store.ListAgentAssignments(t.Context(), instance.ID)
	if err != nil || len(assignments) != 1 || assignments[0].GrantCreated {
		t.Fatalf("wildcard assignment grant ownership = %#v, %v", assignments, err)
	}
}

func TestAgentInstanceStatusRejectsSkippedAndTerminalTransitions(t *testing.T) {
	f := newAdminAuditFixture(t)
	instance, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-status-machine", Name: "tenant-a-agent-status", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-status", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"},
		CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, "ready", ""); !errors.Is(err, ErrAgentInstanceTransition) {
		t.Fatalf("pending -> ready error = %v, want invalid transition", err)
	}
	for _, status := range []string{"provisioning", "waiting_for_agent", "verifying", "ready"} {
		if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, status, ""); err != nil {
			t.Fatalf("status %s: %v", status, err)
		}
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, "pending", ""); !errors.Is(err, ErrAgentInstanceTransition) {
		t.Fatalf("ready -> pending error = %v, want invalid transition", err)
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, "degraded", "verification degraded"); err != nil {
		t.Fatalf("ready -> degraded: %v", err)
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, "failed", "provisioner failed"); err != nil {
		t.Fatalf("degraded -> failed: %v", err)
	}
}

func TestAdminAgentInstanceDeleteAllowsFailedCleanup(t *testing.T) {
	f := newAdminAuditFixture(t)
	instance, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-failed-cleanup", Name: "tenant-a-agent-failed", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-failed", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"}, CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"provisioning", "failed"} {
		if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, status, ""); err != nil {
			t.Fatalf("status %s: %v", status, err)
		}
	}
	response := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/delete", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("failed cleanup delete: HTTP %d: %s", response.Code, response.Body.String())
	}
}

func TestAdminAgentInstanceRebuildAfterFailedOrDeleted(t *testing.T) {
	f := newAdminAuditFixture(t)
	first, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-rebuild-1", Name: "tenant-a-agent-rebuild", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-rebuild", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"}, CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), first.ID, "failed", "initial failure"); err != nil {
		t.Fatal(err)
	}

	// Same name and (cluster, instance) can be recreated once previous instance failed.
	secondBody := map[string]any{
		"request_id":        "req-rebuild-2",
		"name":              "tenant-a-agent-rebuild",
		"tenant_id":         "tenant-a",
		"cluster":           "tenant-a",
		"instance":          "agent-rebuild",
		"namespace":         "doops-agents",
		"gateway_url":       "https://gateway.example.com",
		"image_repository":  "registry.example.com/doops-agent",
		"image_digest":      "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"skill_profile":     "system-admin",
		"skill_slugs":       []string{"k8s", "inspect-host"},
		"kubeconfig_source": "serviceAccount",
	}
	resp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", secondBody)
	if resp.Code != http.StatusOK {
		t.Fatalf("rebuild after failed: HTTP %d: %s", resp.Code, resp.Body.String())
	}
	var second AgentInstance
	if err := json.Unmarshal(resp.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID {
		t.Fatalf("expected new instance ID after failed rebuild, got same %s", second.ID)
	}

	// Active duplicate name or target returns 409 Conflict (never raw DB 500).
	secondBody["request_id"] = "req-rebuild-conflict"
	conflictResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", secondBody)
	if conflictResp.Code != http.StatusConflict {
		t.Fatalf("active duplicate create: HTTP %d: %s", conflictResp.Code, conflictResp.Body.String())
	}

	// Delete transitions pending -> deleting and finally deleted; then another rebuild succeeds.
	delResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+second.ID+"/delete", nil)
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete pending: HTTP %d: %s", delResp.Code, delResp.Body.String())
	}
	if err := f.store.UpdateAgentInstanceStatus(t.Context(), second.ID, "deleted", ""); err != nil {
		t.Fatal(err)
	}
	// Idempotent delete on deleted returns 200.
	idemDel := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+second.ID+"/delete", nil)
	if idemDel.Code != http.StatusOK {
		t.Fatalf("idempotent delete: HTTP %d: %s", idemDel.Code, idemDel.Body.String())
	}
	secondBody["request_id"] = "req-rebuild-3"
	thirdResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances", secondBody)
	if thirdResp.Code != http.StatusOK {
		t.Fatalf("rebuild after deleted: HTTP %d: %s", thirdResp.Code, thirdResp.Body.String())
	}
}

func TestAdminAgentInstanceDeleteAtomicallyRevokesGrantsAndBlocksUserDelete(t *testing.T) {
	f := newAdminAuditFixture(t)
	user, err := f.store.CreateUser("assigned-user")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := f.store.CreateAgentInstance(t.Context(), AgentInstanceCreateRequest{
		RequestID: "req-atomic-del", Name: "tenant-a-agent-atomic", TenantID: "tenant-a",
		Cluster: "tenant-a", Instance: "agent-atomic", Namespace: "doops-agents",
		GatewayURL: "https://gateway.example.com", ImageRepository: "registry.example.com/doops-agent",
		ImageDigest:  "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		SkillProfile: "system-admin", SkillSlugs: []string{"k8s"}, CreatedBy: f.adminAuth.UserID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"provisioning", "waiting_for_agent", "verifying", "ready"} {
		if err := f.store.UpdateAgentInstanceStatus(t.Context(), instance.ID, status, ""); err != nil {
			t.Fatal(err)
		}
	}
	assignResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/assignments", map[string]any{"user_id": user.ID})
	if assignResp.Code != http.StatusOK {
		t.Fatalf("assign: HTTP %d: %s", assignResp.Code, assignResp.Body.String())
	}

	// User referenced by agent_instance_assignments cannot be deleted with raw FK error; fails closed cleanly.
	if err := f.store.DeleteUserByAdmin(f.adminAuth.UserID, user.ID); !errors.Is(err, ErrUserHasReferencedResources) {
		t.Fatalf("DeleteUserByAdmin with assignment = %v, want ErrUserHasReferencedResources", err)
	}

	delResp := credentialHTTPRequest(t, f.mux, f.adminToken, http.MethodPost, "/v1/admin/agent-instances/"+instance.ID+"/delete", nil)
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete ready instance: HTTP %d: %s", delResp.Code, delResp.Body.String())
	}
	grants, err := f.store.ListGrants(user.ID)
	if err != nil || len(grants) != 0 {
		t.Fatalf("expected grants revoked atomically, got %#v, %v", grants, err)
	}
	assignments, err := f.store.ListAgentAssignments(t.Context(), instance.ID)
	if err != nil || len(assignments) != 1 || assignments[0].RevokedAt == "" {
		t.Fatalf("expected assignment marked revoked, got %#v, %v", assignments, err)
	}
	// Historical assignment still blocks hard user deletion cleanly (FK preservation).
	if err := f.store.DeleteUserByAdmin(f.adminAuth.UserID, user.ID); !errors.Is(err, ErrUserHasReferencedResources) {
		t.Fatalf("DeleteUserByAdmin with historical assignment = %v, want ErrUserHasReferencedResources", err)
	}
}

func TestAgentOrchestrationSkillCatalogMatchesRepoSkills(t *testing.T) {
	for _, retired := range []string{"inspect-vm-host", "inspect-ssh-host"} {
		if _, ok := agentOrchestrationKnownSkills[retired]; ok {
			t.Fatalf("retired skill %q must not remain in agentOrchestrationKnownSkills", retired)
		}
	}
	builtinEntries, err := os.ReadDir("skills_builtin")
	if err != nil {
		t.Fatalf("read skills_builtin: %v", err)
	}
	for _, entry := range builtinEntries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		skillMD := filepath.Join("skills_builtin", entry.Name(), "SKILL.md")
		if _, err := os.Stat(skillMD); err != nil {
			continue
		}
		if _, ok := agentOrchestrationKnownSkills[entry.Name()]; !ok {
			t.Fatalf("builtin skill %q missing from agentOrchestrationKnownSkills", entry.Name())
		}
	}
	agentSkillsDir := filepath.Join("..", "..", "..", "..", "skills", "agent")
	agentEntries, err := os.ReadDir(agentSkillsDir)
	if err != nil {
		t.Fatalf("read skills/agent: %v", err)
	}
	for _, entry := range agentEntries {
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(agentSkillsDir, entry.Name(), "SKILL.md")); err != nil {
			continue
		}
		if _, ok := agentOrchestrationKnownSkills[entry.Name()]; !ok {
			t.Fatalf("agent skill %q missing from agentOrchestrationKnownSkills", entry.Name())
		}
	}
}
