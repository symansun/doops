package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
)

type agentInstanceCreateHTTPRequest struct {
	RequestID       string   `json:"request_id"`
	Name            string   `json:"name"`
	TenantID        string   `json:"tenant_id"`
	Cluster         string   `json:"cluster"`
	Instance        string   `json:"instance"`
	Namespace       string   `json:"namespace"`
	GatewayURL      string   `json:"gateway_url"`
	ImageRepository string   `json:"image_repository"`
	ImageDigest     string   `json:"image_digest"`
	SkillProfile    string   `json:"skill_profile"`
	SkillSlugs      []string `json:"skill_slugs"`
	HostAccess      bool     `json:"host_access"`
	Kubeconfig      string   `json:"kubeconfig_source"`
}

type agentInstanceAssignmentHTTP struct {
	UserID string `json:"user_id"`
	User   string `json:"user"`
	Role   string `json:"role"`
}

type agentSkillDescriptor struct {
	Slug     string   `json:"slug"`
	Profiles []string `json:"profiles"`
}

func (h *GatewayHub) HandleAdminAgentInstances(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		instances, err := h.store.ListAgentInstances(r.Context())
		if err != nil {
			http.Error(w, "failed to list agent instances", http.StatusInternalServerError)
			return
		}
		writeJSONHTTP(w, map[string]any{"instances": instances})
	case http.MethodPost:
		var req agentInstanceCreateHTTPRequest
		if err := decodeAgentOrchestrationJSON(w, r, &req); err != nil {
			return
		}
		auth, ok := h.requireAdminAuth(w, r)
		if !ok {
			return
		}
		instance, err := h.store.CreateAgentInstance(r.Context(), AgentInstanceCreateRequest{
			RequestID: req.RequestID, Name: req.Name, TenantID: req.TenantID,
			Cluster: req.Cluster, Instance: req.Instance, Namespace: req.Namespace,
			GatewayURL: req.GatewayURL, ImageRepository: req.ImageRepository,
			ImageDigest: req.ImageDigest, SkillProfile: req.SkillProfile,
			SkillSlugs: req.SkillSlugs, HostAccess: req.HostAccess,
			Kubeconfig: req.Kubeconfig, CreatedBy: auth.UserID,
		})
		if err != nil {
			writeAgentOrchestrationError(w, err)
			return
		}
		writeJSONHTTP(w, instance)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *GatewayHub) HandleAdminAgentSkillCatalog(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	skills := make([]agentSkillDescriptor, 0, len(agentOrchestrationKnownSkills))
	for slug := range agentOrchestrationKnownSkills {
		profiles := make([]string, 0, len(agentOrchestrationKnownProfiles))
		for profile, allowed := range agentOrchestrationProfileSkills {
			if _, ok := allowed[slug]; ok {
				profiles = append(profiles, profile)
			}
		}
		sort.Strings(profiles)
		skills = append(skills, agentSkillDescriptor{Slug: slug, Profiles: profiles})
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Slug < skills[j].Slug })
	profiles := make([]string, 0, len(agentOrchestrationKnownProfiles))
	for profile := range agentOrchestrationKnownProfiles {
		profiles = append(profiles, profile)
	}
	sort.Strings(profiles)
	writeJSONHTTP(w, map[string]any{"profiles": profiles, "skills": skills})
}

func (h *GatewayHub) HandleAdminAgentInstance(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, action, ok := parseAgentInstancePath(r.URL.Path)
	if !ok {
		http.Error(w, "agent instance id is required", http.StatusBadRequest)
		return
	}
	switch action {
	case "":
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		instance, err := h.store.GetAgentInstance(r.Context(), id)
		if err != nil {
			writeAgentOrchestrationError(w, err)
			return
		}
		assignments, err := h.store.ListAgentAssignments(r.Context(), id)
		if err != nil {
			http.Error(w, "failed to list assignments", http.StatusInternalServerError)
			return
		}
		writeJSONHTTP(w, map[string]any{"instance": instance, "assignments": assignments})
	case "assignments":
		h.handleAgentInstanceAssignment(w, r, id)
	case "delete":
		h.handleAgentInstanceDelete(w, r, id)
	default:
		http.Error(w, "unknown agent instance action", http.StatusNotFound)
	}
}

func (h *GatewayHub) handleAgentInstanceAssignment(w http.ResponseWriter, r *http.Request, id string) {
	switch r.Method {
	case http.MethodGet:
		assignments, err := h.store.ListAgentAssignments(r.Context(), id)
		if err != nil {
			http.Error(w, "failed to list assignments", http.StatusInternalServerError)
			return
		}
		writeJSONHTTP(w, map[string]any{"assignments": assignments})
	case http.MethodPost:
		var req agentInstanceAssignmentHTTP
		if err := decodeAgentOrchestrationJSON(w, r, &req); err != nil {
			return
		}
		auth, ok := h.requireAdminAuth(w, r)
		if !ok {
			return
		}
		userID, err := h.resolveUserID(req.UserID, req.User)
		if err != nil {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		role := strings.TrimSpace(req.Role)
		if role == "" {
			role = "operator"
		}
		assignment, err := h.store.AssignAgentInstanceWithGrant(r.Context(), id, userID, role, auth.UserID)
		if err != nil {
			writeAgentOrchestrationError(w, err)
			return
		}
		writeJSONHTTP(w, map[string]any{"assignment": assignment, "target_granted": true})
	case http.MethodDelete:
		userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
		if userID == "" {
			http.Error(w, "user_id is required", http.StatusBadRequest)
			return
		}
		if err := h.store.RevokeAgentInstanceAssignment(r.Context(), id, userID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "assignment not found", http.StatusNotFound)
				return
			}
			http.Error(w, "failed to revoke assignment", http.StatusInternalServerError)
			return
		}
		writeJSONHTTP(w, map[string]any{"instance_id": id, "user_id": userID, "revoked": true})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *GatewayHub) handleAgentInstanceDelete(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	instance, err := h.store.GetAgentInstance(r.Context(), id)
	if err != nil {
		writeAgentOrchestrationError(w, err)
		return
	}
	if instance.Status == "deleted" {
		writeJSONHTTP(w, map[string]any{"instance": id, "status": "deleted", "target_grants_revoked": true})
		return
	}
	assignments, err := h.store.ListAgentAssignments(r.Context(), id)
	if err != nil {
		http.Error(w, "failed to list assignments", http.StatusInternalServerError)
		return
	}
	for _, assignment := range assignments {
		if assignment.RevokedAt == "" {
			if err := h.store.RevokeAgentInstanceAssignment(r.Context(), id, assignment.UserID); err != nil {
				http.Error(w, "failed to revoke assignment", http.StatusInternalServerError)
				return
			}
		}
	}
	if err := h.store.UpdateAgentInstanceStatus(r.Context(), id, "deleting", "administrator requested deletion"); err != nil {
		writeAgentOrchestrationError(w, err)
		return
	}
	writeJSONHTTP(w, map[string]any{"instance": id, "status": "deleting", "target_grants_revoked": true})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dst); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return err
	}
	return nil
}

func decodeAgentOrchestrationJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		http.Error(w, "invalid request", http.StatusBadRequest)
		return err
	}
	return nil
}

func parseAgentInstancePath(path string) (string, string, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 4 || parts[0] != "v1" || parts[1] != "admin" || parts[2] != "agent-instances" || parts[3] == "" {
		return "", "", false
	}
	id := parts[3]
	action := ""
	if len(parts) > 4 {
		if len(parts) != 5 {
			return "", "", false
		}
		action = parts[4]
	}
	return id, action, true
}

func writeAgentOrchestrationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrAgentInstanceNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, ErrAgentInstanceConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, ErrAgentInstanceInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, "agent orchestration failed", http.StatusInternalServerError)
	}
}
