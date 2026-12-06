package server

import (
	"encoding/json"
	"errors"
	"net/http"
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
