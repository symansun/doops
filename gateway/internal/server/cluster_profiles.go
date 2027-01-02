package server

import (
	"context"

	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
)

type clusterProfileStore interface {
	ListClusterProfiles(ctx context.Context, auth TokenAuth) ([]clusterProfile, error)
	MutateClusterProfile(ctx context.Context, auth TokenAuth, op string, profile clusterProfile, cluster, instance, verified string) error
}

func resolveClusterProfileStore(h *GatewayHub) clusterProfileStore {
	rt := hubRuntimeStore(h)
	if cp, ok := rt.(clusterProfileStore); ok {
		return cp
	}

	return nil
}

type clusterProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Contact     string `json:"contact"`
	Revision    int64  `json:"revision"`
}

func (h *GatewayHub) HandleClusterProfiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	a, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveClusterProfileStore(h)
	if store == nil {
		catalogHTTP(w, nil, assetIssue(http.StatusNotImplemented, "cluster_profiles_backend_unsupported"))
		return
	}
	ctx := r.Context()
	if r.Method == "GET" {
		out, e := store.ListClusterProfiles(ctx, a)
		catalogHTTP(w, map[string]any{"profiles": out}, e)
		return
	}
	if r.Method != "POST" {
		catalogHTTP(w, nil, assetIssue(405, "method_not_allowed"))
		return
	}
	var req struct {
		clusterProfile
		Op       string `json:"op"`
		Cluster  string `json:"cluster"`
		Instance string `json:"instance"`
		Verified string `json:"verified_at"`
	}
	if !catalogDecode(w, r, &req) {
		catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
		return
	}
	switch req.Op {
	case "create":
		if req.ID != "" || req.Revision != 0 {
			catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
			return
		}
		req.ID = "k-" + agentserver.RandomHex(12)
	case "update", "delete", "unlink":
		if !monitorID(req.ID) || req.Revision < 0 {
			catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
			return
		}
	default:
		catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
		return
	}
	if (req.Op == "create" || req.Op == "update") && (!catalogText(req.Name, false) || !catalogText(req.Contact, true) || !catalogText(req.Environment, true)) {
		catalogHTTP(w, nil, assetIssue(400, "invalid_label"))
		return
	}
	err = store.MutateClusterProfile(ctx, a, req.Op, req.clusterProfile, req.Cluster, req.Instance, req.Verified)
	catalogHTTP(w, map[string]string{"id": req.ID}, err)
}
