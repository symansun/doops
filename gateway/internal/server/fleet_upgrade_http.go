package server

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
)

type fleetUpgradeHTTPHandler struct {
	hub *GatewayHub
	svc *fleetUpgradeService
}

func newFleetUpgradeHTTPHandler(hub *GatewayHub, svc *fleetUpgradeService) *fleetUpgradeHTTPHandler {
	return &fleetUpgradeHTTPHandler{hub: hub, svc: svc}
}

// Handle dispatches /v1/admin/upgrades/... (platform-admin only).
func (h *fleetUpgradeHTTPHandler) Handle(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.hub.requireAdminAuth(w, r)
	if !ok {
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/v1/admin/upgrades")
	trimmed = strings.Trim(trimmed, "/")
	parts := []string{}
	if trimmed != "" {
		parts = strings.Split(trimmed, "/")
	}
	if len(parts) == 0 || parts[0] == "overview" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		overview, err := h.svc.BuildOverview()
		if err != nil {
			http.Error(w, "failed to load upgrade overview: "+err.Error(), http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, overview)
		return
	}

	switch parts[0] {
	case "releases":
		h.handleReleases(w, r, auth, parts[1:])
	case "policies":
		h.handlePolicies(w, r, auth, parts[1:])
	case "rollouts":
		h.handleRollouts(w, r, auth, parts[1:])
	case "discover":
		h.handleDiscover(w, r, auth)
	default:
		http.Error(w, "Not Found", http.StatusNotFound)
	}
}

func (h *fleetUpgradeHTTPHandler) handleReleases(w http.ResponseWriter, r *http.Request, auth TokenAuth, rest []string) {
	switch r.Method {
	case http.MethodGet:
		agentserver.WriteJSONHTTP(w, map[string]any{"releases": h.svc.store.ListReleases()})
	case http.MethodPost, http.MethodPut:
		var rec FleetReleaseRecord
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rec); err != nil {
			http.Error(w, "invalid release payload", http.StatusBadRequest)
			return
		}
		rec.CreatedBy = agentserver.FirstNonEmptyString(auth.UserName, auth.UserID)
		saved, err := h.svc.store.UpsertRelease(r.Context(), rec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"release": saved})
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" && len(rest) > 0 {
			id = strings.TrimSpace(rest[0])
		}
		if id == "" {
			http.Error(w, "release id or version is required", http.StatusBadRequest)
			return
		}
		removed, err := h.svc.store.DeleteRelease(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !removed {
			http.Error(w, "release not found", http.StatusNotFound)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"deleted": true, "id": id})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *fleetUpgradeHTTPHandler) handlePolicies(w http.ResponseWriter, r *http.Request, auth TokenAuth, rest []string) {
	switch r.Method {
	case http.MethodGet:
		agentserver.WriteJSONHTTP(w, map[string]any{"policies": h.svc.store.ListPolicies()})
	case http.MethodPost, http.MethodPut:
		var pol FleetClusterPolicy
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&pol); err != nil {
			http.Error(w, "invalid cluster policy payload", http.StatusBadRequest)
			return
		}
		pol.UpdatedBy = agentserver.FirstNonEmptyString(auth.UserName, auth.UserID)
		saved, err := h.svc.store.UpsertPolicy(r.Context(), pol)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"policy": saved})
	case http.MethodDelete:
		cluster := strings.TrimSpace(r.URL.Query().Get("cluster"))
		if cluster == "" && len(rest) > 0 {
			cluster = strings.TrimSpace(rest[0])
		}
		if cluster == "" {
			http.Error(w, "cluster is required", http.StatusBadRequest)
			return
		}
		removed, err := h.svc.store.DeletePolicy(r.Context(), cluster)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !removed {
			http.Error(w, "policy not found", http.StatusNotFound)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"deleted": true, "cluster": cluster})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *fleetUpgradeHTTPHandler) handleRollouts(w http.ResponseWriter, r *http.Request, auth TokenAuth, rest []string) {
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			agentserver.WriteJSONHTTP(w, map[string]any{"rollouts": h.svc.store.ListRollouts(30)})
		case http.MethodPost:
			var req fleetRolloutRequest
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
				http.Error(w, "invalid rollout payload", http.StatusBadRequest)
				return
			}
			rollout, err := h.svc.StartRollout(r.Context(), auth, req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"rollout": rollout})
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	rolloutID := strings.TrimSpace(rest[0])
	if len(rest) == 1 {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		rollout, ok := h.svc.store.GetRollout(rolloutID)
		if !ok {
			http.Error(w, "rollout not found", http.StatusNotFound)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"rollout": rollout})
		return
	}

	action := strings.TrimSpace(rest[1])
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	switch action {
	case "cancel":
		rollout, err := h.svc.CancelRollout(r.Context(), rolloutID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"rollout": rollout})
	case "resume":
		rollout, err := h.svc.ResumeRollout(r.Context(), auth, rolloutID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"rollout": rollout})
	case "rollback":
		var body struct {
			Targets []fleetTargetRefSpec `json:"targets,omitempty"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
		rollout, err := h.svc.RollbackRollout(r.Context(), auth, rolloutID, body.Targets)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"rollout": rollout})
	default:
		http.Error(w, "Not Found", http.StatusNotFound)
	}
}

func (h *fleetUpgradeHTTPHandler) handleDiscover(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Cluster          string `json:"cluster"`
		Instance         string `json:"instance"`
		DelegateInstance string `json:"delegate_instance,omitempty"`
		Namespace        string `json:"namespace,omitempty"`
		Workload         string `json:"workload,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid discover payload", http.StatusBadRequest)
		return
	}
	res, err := h.svc.DiscoverTarget(r.Context(), auth, req.Cluster, req.Instance, req.DelegateInstance, req.Namespace, req.Workload)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]any{"discovery": res})
}
