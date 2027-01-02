package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
)

type workspaceAsset struct {
	Kind     string `json:"kind"`
	ID       string `json:"asset_id"`
	Name     string `json:"name"`
	Address  string `json:"address,omitempty"`
	Linked   bool   `json:"linked"`
	Assigned bool   `json:"assigned"`
}
type workspaceTarget struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}
type scopeChange struct {
	workspaceTarget
	Kind     string `json:"kind"`
	ID       string `json:"asset_id"`
	Assigned *bool  `json:"assigned"`
}

type workspaceAssetStore interface {
	ReadWorkspaceAssets(r *http.Request, auth TokenAuth) (any, error)
	ChangeWorkspaceAsset(w http.ResponseWriter, r *http.Request, auth TokenAuth) (any, error)
}

func resolveWorkspaceAssetStore(h *GatewayHub) workspaceAssetStore {
	rt := hubRuntimeStore(h)
	if ws, ok := rt.(workspaceAssetStore); ok {
		return ws
	}

	return nil
}

func (h *GatewayHub) HandleAgentAssetScope(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveWorkspaceAssetStore(h)
	if store == nil {
		p := machineInventoryProblem{http.StatusNotImplemented, "agent_asset_scope_backend_unsupported", "workspace asset backend unsupported"}
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		result, err = store.ReadWorkspaceAssets(r, auth)
	case http.MethodPost:
		result, err = store.ChangeWorkspaceAsset(w, r, auth)
	default:
		err = machineInventoryProblem{405, "method_not_allowed", "method not allowed"}
	}
	if err != nil {
		p := publicInventoryProblem(err)
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	agentserver.WriteJSONHTTP(w, result)
}
