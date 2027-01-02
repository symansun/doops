package server

import (
	"bytes"
	"context"

	"encoding/json"
	"errors"

	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const inventoryJSONBytes = 2 << 20

type machineInventoryRequest struct {
	Action           string                 `json:"action"`
	Scope            *string                `json:"scope"`
	Machine          *machineInventoryInput `json:"machine"`
	ExpectedRevision *int64                 `json:"expected_revision"`
	PreviewToken     *string                `json:"preview_token"`
	CSV              *string                `json:"csv"`
	AssetIDs         []string               `json:"asset_ids,omitempty"`
	CredentialID     string                 `json:"credential_id,omitempty"`
	SSHPort          *int                   `json:"ssh_port,omitempty"`
	Username         *string                `json:"username,omitempty"`
	Cluster          *string                `json:"cluster,omitempty"`
	Instance         *string                `json:"instance,omitempty"`
	LifecycleState   string                 `json:"lifecycle_state,omitempty"`
	AddTags          []string               `json:"add_tags,omitempty"`
	RemoveTags       []string               `json:"remove_tags,omitempty"`
}

type machineInventoryProblem struct {
	status  int
	code    string
	message string
}

func (e machineInventoryProblem) Error() string { return e.message }
func machineBadRequest(code, msg string) machineInventoryProblem {
	return machineInventoryProblem{http.StatusBadRequest, code, msg}
}
func publicInventoryProblem(err error) machineInventoryProblem {
	var problem machineInventoryProblem
	if errors.As(err, &problem) {
		return problem
	}
	return machineInventoryProblem{http.StatusServiceUnavailable, "machine_inventory_unavailable", "machine inventory unavailable"}
}

func readInventoryRequest(w http.ResponseWriter, r *http.Request) (machineInventoryRequest, error) {
	var req machineInventoryRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inventoryJSONBytes))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return req, machineInventoryProblem{http.StatusRequestEntityTooLarge, "request_too_large", "request exceeds 2 MiB"}
		}
		return req, machineBadRequest("invalid_inventory_request", "invalid request body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !utf8.Valid(body) || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		return machineInventoryRequest{}, machineBadRequest("invalid_inventory_request", "invalid JSON or unsupported inventory field")
	}
	switch req.Action {
	case "create", "update":
		if req.Machine == nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil {
			return req, machineBadRequest("invalid_inventory_request", "expected a machine record")
		}
		if req.Action == "update" && (req.ExpectedRevision == nil || *req.ExpectedRevision < 1) {
			return req, machineBadRequest("invalid_revision", "update requires a positive expected_revision")
		}
		if req.Action == "create" && req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_revision", "expected_revision is only valid for update")
		}
	case "preview", "import":
		if req.Scope != nil && *req.Scope == machineLoginScope {
			return req, machineBadRequest("machine_login_import_retired", "machine_and_credentials import is retired; create a managed opaque credential and bind it via action=bind_credential")
		}
		if req.Scope != nil && *req.Scope != machineMetadataScope {
			return req, machineBadRequest("invalid_inventory_request", "unknown machine import scope")
		}
		if req.CSV == nil || req.Machine != nil || req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_inventory_request", "expected a csv string")
		}
	case "bind_credential":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for bind_credential")
		}
	case "unbind_credential", "verify_ssh", "delete":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil || req.CredentialID != "" || req.SSHPort != nil || req.Username != nil || req.Cluster != nil || req.Instance != nil || req.LifecycleState != "" || len(req.AddTags) > 0 || len(req.RemoveTags) > 0 {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for "+req.Action)
		}
		if req.Action == "delete" && len(req.AssetIDs) == 0 {
			return req, machineBadRequest("invalid_inventory_request", "delete requires asset_ids")
		}
	case "set_lifecycle":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil || req.CredentialID != "" || req.SSHPort != nil || req.Username != nil || req.Cluster != nil || req.Instance != nil || len(req.AddTags) > 0 || len(req.RemoveTags) > 0 {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for set_lifecycle")
		}
		if req.LifecycleState != "active" && req.LifecycleState != "inactive" {
			return req, machineBadRequest("invalid_lifecycle_state", "lifecycle_state must be active or inactive")
		}
		if len(req.AssetIDs) == 0 {
			return req, machineBadRequest("invalid_inventory_request", "set_lifecycle requires asset_ids")
		}
	case "set_tags":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil || req.CredentialID != "" || req.SSHPort != nil || req.Username != nil || req.Cluster != nil || req.Instance != nil || req.LifecycleState != "" {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for set_tags")
		}
		if len(req.AssetIDs) == 0 {
			return req, machineBadRequest("invalid_inventory_request", "set_tags requires asset_ids")
		}
		if len(req.AddTags) == 0 && len(req.RemoveTags) == 0 {
			return req, machineBadRequest("invalid_tags", "set_tags requires add_tags or remove_tags")
		}
	default:
		return machineInventoryRequest{}, machineBadRequest("invalid_inventory_request", "unsupported inventory action")
	}
	return req, nil
}

type machineHardwareSpecPatch struct {
	AssetID   string
	CPUCount  *int64
	MemoryGiB *float64
	DiskGiB   *float64
}

func backfillMachineHardwareSpecs(ctx context.Context, store machineInventoryStore, patches []machineHardwareSpecPatch) (int, error) {
	if store == nil || len(patches) == 0 {
		return 0, nil
	}
	if mongoStore, ok := asMongoGatewayStore(store); ok {
		return backfillMongoMachineHardwareSpecs(ctx, mongoStore, patches)
	}
	return 0, nil
}

type machineInventoryStore interface {
	ReadMachineInventory(r *http.Request, auth TokenAuth) (any, error)
	PostMachineInventory(ctx context.Context, auth TokenAuth, req machineInventoryRequest, parseErr error) (any, error)
	LoadMachinesForSSHVerify(ctx context.Context, assetIDs []string) ([]inventoryMachine, map[string]int, error)
	ResolveMonitorSSHMachines(ctx context.Context, plan monitorRunPlan, actorID string, isAdmin bool, allowed func(inventoryMachine) bool) ([]resolvedMonitorSSHMachine, error)
}

func resolveMachineInventoryStore(h *GatewayHub) machineInventoryStore {
	rt := hubRuntimeStore(h)
	if ms, ok := rt.(machineInventoryStore); ok {
		return ms
	}

	return nil
}

// HandleMachineInventory serves /v1/assets/machines. Gateway startup ensures
// the inventory schema exists; a missing or corrupt table still fails closed
// as a 503 service error.
func (h *GatewayHub) HandleMachineInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveMachineInventoryStore(h)
	if store == nil {
		p := machineInventoryProblem{http.StatusNotImplemented, "machine_inventory_backend_unsupported", "machine inventory backend unsupported"}
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		result, err = store.ReadMachineInventory(r, auth)
	case http.MethodPost:
		req, parseErr := readInventoryRequest(w, r)
		if parseErr == nil && req.Action == "verify_ssh" {
			result, err = h.verifyMachineInventorySSH(r.Context(), auth, req)
		} else {
			result, err = store.PostMachineInventory(r.Context(), auth, req, parseErr)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		err = machineInventoryProblem{http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"}
	}
	if err != nil {
		p := publicInventoryProblem(err)
		agentserver.WriteDoopsError(w, p.status, "", agentserver.DoopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	agentserver.WriteJSONHTTP(w, result)
}

// A preview gives the caller the batch id before any write, allowing an
// interrupted confirmation to be looked up after reconnect or restart.

// Action is from the decoder's allowlist. Invalid payloads get a fixed label.

// Only a validated scope and CSV can supply the audit correlation ID.

func normalizeBatchMachineIDs(raw []string, action string) ([]string, error) {
	if len(raw) == 0 || len(raw) > 100 {
		return nil, machineBadRequest("invalid_asset_ids", action+" requires between 1 and 100 asset_ids")
	}
	seen := make(map[string]struct{}, len(raw))
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(item)
		if !agentserver.SafeMachineID(id) {
			return nil, machineBadRequest("invalid_asset_id", "invalid machine asset_id")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

func normalizeDeleteMachineIDs(raw []string) ([]string, error) {
	return normalizeBatchMachineIDs(raw, "delete")
}
