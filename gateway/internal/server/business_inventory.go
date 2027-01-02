package server

import (
	"bytes"
	"context"

	"encoding/json"
	"errors"

	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"unicode/utf8"
)

type businessInventoryRequest struct {
	Action           string               `json:"action"`
	AssetID          string               `json:"asset_id,omitempty"`
	AssetIDs         []string             `json:"asset_ids,omitempty"`
	Active           *bool                `json:"active,omitempty"`
	System           *businessSystemInput `json:"system"`
	ExpectedRevision *int64               `json:"expected_revision"`
}

func readBusinessRequest(w http.ResponseWriter, r *http.Request) (businessInventoryRequest, error) {
	var req businessInventoryRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inventoryJSONBytes))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return req, machineInventoryProblem{413, "request_too_large", "请求超过 2 MiB"}
		}
		return req, machineBadRequest("invalid_inventory_request", "无法读取请求")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !utf8.Valid(body) || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		return businessInventoryRequest{}, machineBadRequest("invalid_inventory_request", "请提交 create、update 或 delete 以及完整的系统信息")
	}
	switch req.Action {
	case "create":
		if req.System == nil || req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_revision", "新建系统须提供完整系统信息且不得传入 expected_revision")
		}
	case "update":
		if req.System == nil || req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return req, machineBadRequest("invalid_revision", "更新系统时须提供已读取的 expected_revision")
		}
	case "delete":
		if req.System != nil || !agentserver.SafeMachineID(req.AssetID) || req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return req, machineBadRequest("invalid_revision", "删除系统时须提供有效的 asset_id 与 expected_revision")
		}
	case "batch_set_active":
		if req.System != nil || req.ExpectedRevision != nil || req.AssetID != "" || req.Active == nil {
			return req, machineBadRequest("invalid_inventory_request", "批量启停系统须提供 asset_ids 与 active")
		}
		if _, err := normalizeBatchMachineIDs(req.AssetIDs, "batch_set_active"); err != nil {
			return req, err
		}
	default:
		return businessInventoryRequest{}, machineBadRequest("invalid_inventory_request", "请提交 create、update、delete 或 batch_set_active 以及完整的系统信息")
	}
	return req, nil
}

func businessProblem(err error) machineInventoryProblem {
	var p machineInventoryProblem
	if errors.As(err, &p) {
		return p
	}
	return machineInventoryProblem{503, "business_inventory_unavailable", "业务系统台账暂不可用，请检查 Gateway 及数据库迁移"}
}

type businessInventoryStore interface {
	ListBusinessInventory(ctx context.Context, auth TokenAuth) ([]inventoryBusinessSystem, error)
	PostBusinessInventory(ctx context.Context, auth TokenAuth, req businessInventoryRequest, parseErr error) (any, error)
}

func resolveBusinessInventoryStore(h *GatewayHub) businessInventoryStore {
	rt := hubRuntimeStore(h)
	if bs, ok := rt.(businessInventoryStore); ok {
		return bs
	}

	return nil
}

func (h *GatewayHub) HandleBusinessInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveBusinessInventoryStore(h)
	if store == nil {
		p := machineInventoryProblem{http.StatusNotImplemented, "business_inventory_backend_unsupported", "business inventory backend unsupported"}
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		var systems []inventoryBusinessSystem
		systems, err = store.ListBusinessInventory(r.Context(), auth)
		if err == nil {
			result = map[string]any{"systems": systems}
		}
	case http.MethodPost:
		req, parseErr := readBusinessRequest(w, r)
		result, err = store.PostBusinessInventory(r.Context(), auth, req, parseErr)
	default:
		w.Header().Set("Allow", "GET, POST")
		err = machineInventoryProblem{405, "method_not_allowed", "此接口支持 GET 和 POST"}
	}
	if err != nil {
		p := businessProblem(err)
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	agentserver.WriteJSONHTTP(w, result)
}

// Reserve the writer before checking the current role, revision and sources.
