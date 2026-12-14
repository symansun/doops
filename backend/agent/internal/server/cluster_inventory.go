package server

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type inventoryRequest struct {
	Action    string                 `json:"action"`
	AssetID   string                 `json:"asset_id"`
	Name      string                 `json:"name"`
	Cluster   string                 `json:"cluster"`
	Instance  string                 `json:"instance"`
	Namespace inventoryNamespaceName `json:"namespace"`
}

// Only omission requests a cluster-wide list. Invalid, null or blank values
// cannot turn a scoped probe into a broader one.
type inventoryNamespaceName string

var inventoryNamespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
var inventoryKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,252}$`)

func (n *inventoryNamespaceName) UnmarshalJSON(raw []byte) error {
	var name string
	if json.Unmarshal(raw, &name) != nil || !inventoryNamespacePattern.MatchString(name) {
		return errors.New("invalid namespace")
	}
	*n = inventoryNamespaceName(name)
	return nil
}

type inventoryNamespace struct {
	Name                string `json:"name"`
	UID                 string `json:"uid,omitempty"`
	NamespaceObservedAt string `json:"namespace_observed_at,omitempty"`
	PodsListedAt        string `json:"pods_listed_at,omitempty"`
	Scope               string `json:"scope"`
	VerifiedAt          string `json:"verified_at"`
	VerifiedBy          string `json:"verified_by"`
}

type inventoryCluster struct {
	AssetID    string               `json:"asset_id"`
	Name       string               `json:"name"`
	Cluster    string               `json:"cluster"`
	Instance   string               `json:"instance"`
	Status     string               `json:"status"`
	Scope      string               `json:"scope"`
	VerifiedAt string               `json:"verified_at"`
	VerifiedBy string               `json:"verified_by"`
	Namespaces []inventoryNamespace `json:"namespaces"`
}

type inventoryFailure struct {
	status int
	code   string
}

func (e inventoryFailure) Error() string { return e.code }

func inventoryHTTPError(w http.ResponseWriter, err error) {
	var failure inventoryFailure
	if !errors.As(err, &failure) {
		failure = inventoryFailure{503, "cluster_inventory_unavailable"}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(failure.status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": failure.code, "code": failure.code, "namespaces": []inventoryNamespace{}})
}

type clusterInventoryStore interface {
	ListInventoryClusters(ctx context.Context, auth TokenAuth) ([]inventoryCluster, error)
	AuthorizeClusterImport(ctx context.Context, auth TokenAuth, req inventoryRequest) error
	CommitClusterImport(ctx context.Context, auth TokenAuth, req inventoryRequest, agentGeneration uint64, namespaces []inventoryNamespace, auditID int64) (inventoryCluster, error)
}

func resolveClusterInventoryStore(h *GatewayHub) clusterInventoryStore {
	rt := hubRuntimeStore(h)
	if cs, ok := rt.(clusterInventoryStore); ok {
		return cs
	}

	return nil
}

func (h *GatewayHub) HandleClusterInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveClusterInventoryStore(h)
	if store == nil {
		inventoryHTTPError(w, inventoryFailure{http.StatusNotImplemented, "cluster_inventory_backend_unsupported"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		clusters, err := store.ListInventoryClusters(r.Context(), auth)
		if err != nil {
			inventoryHTTPError(w, err)
			return
		}
		writeJSONHTTP(w, map[string]any{"clusters": clusters})
	case http.MethodPost:
		var req inventoryRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&req) != nil || decoder.Decode(&struct{}{}) != io.EOF || !req.valid() {
			inventoryHTTPError(w, inventoryFailure{400, "invalid_inventory_request"})
			return
		}
		row, err := h.observeClusterInventory(r.Context(), store, auth, req)
		if err != nil {
			inventoryHTTPError(w, err)
			return
		}
		writeJSONHTTP(w, row)
	default:
		w.Header().Set("Allow", "GET, POST")
		inventoryHTTPError(w, inventoryFailure{405, "method_not_allowed"})
	}
}

func (req inventoryRequest) valid() bool {
	return (req.Action == "discover" || req.Action == "import" || req.Action == "attach") &&
		inventoryKeyPattern.MatchString(req.Cluster) && inventoryKeyPattern.MatchString(req.Instance) &&
		(req.AssetID == "" || inventoryKeyPattern.MatchString(req.AssetID)) &&
		len(req.Name) <= 256 && strings.TrimSpace(req.Name) == req.Name && strings.IndexFunc(req.Name, unicode.IsControl) < 0 &&
		(req.Action == "discover" || (req.AssetID != "" && req.Name != ""))
}

func (h *GatewayHub) observeClusterInventory(ctx context.Context, store clusterInventoryStore, auth TokenAuth, req inventoryRequest) (inventoryCluster, error) {
	scope := "list_namespaces"
	if req.Namespace != "" {
		scope = "list_pods"
	}
	row := inventoryCluster{AssetID: req.AssetID, Name: req.Name, Cluster: req.Cluster, Instance: req.Instance,
		Scope: scope, VerifiedBy: auth.UserID, Status: "online"}
	if h.targetStore == nil {
		return row, inventoryFailure{http.StatusNotImplemented, "cluster_inventory_backend_unsupported"}
	}
	session := "inventory-" + randomHex(10)
	auditID, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance,
		Action: GatewayAction("cluster_inventory:" + req.Action), Session: session,
		CommandSummary: fmt.Sprintf("asset_id=%s scope=%s namespace=%s", req.AssetID, scope, req.Namespace)}.withAuth(auth))
	if err != nil {
		return row, err
	}
	committed, err := h.verifyInventoryObservation(ctx, store, auth, req, session, auditID)
	if err != nil {
		failure := inventoryFailure{503, "cluster_inventory_unavailable"}
		var classified inventoryFailure
		if errors.As(err, &classified) {
			failure = classified
		}
		if finishErr := h.targetStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: failure.code}); finishErr != nil {
			return row, finishErr
		}
		return row, err
	}
	return committed, nil
}

func (h *GatewayHub) verifyInventoryObservation(ctx context.Context, store clusterInventoryStore, auth TokenAuth, req inventoryRequest, session string, auditID int64) (inventoryCluster, error) {
	if err := store.AuthorizeClusterImport(ctx, auth, req); err != nil {
		return inventoryCluster{}, err
	}
	agent := h.getAgent(req.Cluster, req.Instance)
	if agent == nil || agent.Cluster != req.Cluster || agent.Instance != req.Instance {
		return inventoryCluster{}, inventoryFailure{503, "target_offline"}
	}
	readCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 30*time.Second)
	defer cancel()
	namespaces, err := h.readInventoryNamespaces(readCtx, req, session)
	if err != nil {
		return inventoryCluster{}, err
	}
	return store.CommitClusterImport(ctx, auth, req, agent.Generation, namespaces, auditID)
}

// A grant lets the creator publish their own pending profile to that target,
// never adopt another cluster, or broaden the sources of an existing one.
