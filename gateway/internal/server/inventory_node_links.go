package server

import (
	"context"

	"encoding/json"
	"errors"

	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"regexp"
)

type nodeLinkKey struct {
	AssetID   string `json:"asset_id"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
	NodeName  string `json:"node_name"`
	MachineID string `json:"machine_id"`
}

type inventoryNodeLink struct {
	nodeLinkKey
	Source string `json:"source"`
}

type nodeLinkRequest struct {
	Action string `json:"action"`
	nodeLinkKey
}

var inventoryNodeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

type nodeLinkStore interface {
	ListNodeLinks(ctx context.Context, auth TokenAuth) ([]inventoryNodeLink, error)
	ChangeNodeLink(ctx context.Context, auth TokenAuth, req nodeLinkRequest, valid bool) error
}

func resolveNodeLinkStore(h *GatewayHub) nodeLinkStore {
	rt := hubRuntimeStore(h)
	if nl, ok := rt.(nodeLinkStore); ok {
		return nl
	}

	return nil
}

// HandleAssetNodeLinks serves manual inventory mappings on /v1/assets/node-links.
func (h *GatewayHub) HandleAssetNodeLinks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveNodeLinkStore(h)
	if store == nil {
		problem := machineInventoryProblem{http.StatusNotImplemented, "node_links_backend_unsupported", "node link backend unsupported"}
		agentserver.WriteDoopsError(w, problem.status, "", agentserver.DoopsErrorResponse{Error: problem.code, Code: problem.code, Message: problem.message})
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		var links []inventoryNodeLink
		links, err = store.ListNodeLinks(r.Context(), auth)
		result = map[string]any{"links": links}
	case http.MethodPost:
		var req nodeLinkRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		valid := dec.Decode(&req) == nil && dec.Decode(new(any)) == io.EOF && (req.Action == "bind" || req.Action == "unbind") &&
			agentserver.SafeMachineID(req.MachineID) && inventoryKeyPattern.MatchString(req.AssetID) && inventoryKeyPattern.MatchString(req.Cluster) &&
			inventoryKeyPattern.MatchString(req.Instance) && len(req.NodeName) <= 253 && inventoryNodeName.MatchString(req.NodeName) &&
			agentserver.InventoryMetadata(req.AssetID) && agentserver.InventoryMetadata(req.Cluster) && agentserver.InventoryMetadata(req.Instance) && agentserver.InventoryMetadata(req.NodeName)
		err = store.ChangeNodeLink(r.Context(), auth, req, valid)
		result = map[string]any{"action": req.Action, "link": inventoryNodeLink{req.nodeLinkKey, "manual"}}
	default:
		w.Header().Set("Allow", "GET, POST")
		err = machineInventoryProblem{405, "method_not_allowed", "method not allowed"}
	}
	if err != nil {
		problem := nodeLinkProblem(err)
		agentserver.WriteDoopsError(w, problem.status, "", agentserver.DoopsErrorResponse{Error: problem.code, Code: problem.code, Message: problem.message})
		return
	}
	agentserver.WriteJSONHTTP(w, result)
}

func nodeLinkProblem(err error) machineInventoryProblem {
	var p machineInventoryProblem
	if errors.As(err, &p) {
		return p
	}
	return machineInventoryProblem{503, "node_links_unavailable", "node link inventory unavailable"}
}

// Match UserCanUseTarget independently for both endpoints. Only an admin
// can see a machine without a target, even with an existing */* grant.

// Reserve the writer before reading the current role and the exact parents.
