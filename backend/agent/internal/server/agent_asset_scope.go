package server

import (
	"net/http"
)

// Catalog assignments expose inventory metadata to an exact target workspace.
// Diagnostic claims, cluster sources, user grants and secret bindings have their own lifecycles.
// Written as a derived table (no WITH CTE) so SQLite, MySQL 5.7, and MySQL 8.0/8.4 execute it identically.
const workspaceCatalog = `(
 SELECT c.*, n.id IS NOT NULL AS linked, a.asset_id IS NOT NULL AS assigned FROM (
  SELECT 'machine' AS kind,asset_id AS id,name,address FROM inventory_machines UNION ALL
  SELECT 'cluster',asset_id,min(name),'' FROM cluster_inventory_sources GROUP BY asset_id UNION ALL
  SELECT 'system',asset_id,name,'' FROM inventory_business_systems
 ) AS c
 LEFT JOIN (
  SELECT 'machine' AS kind,asset_id AS id FROM inventory_machines WHERE cluster=? AND instance=? UNION
  SELECT 'cluster',asset_id FROM cluster_inventory_sources WHERE cluster=? AND instance=? UNION
  SELECT 'system',asset_id FROM inventory_business_deployments WHERE cluster=? AND instance=?
 ) AS n ON n.kind=c.kind AND n.id=c.id
 LEFT JOIN inventory_agent_assets a ON a.cluster=? AND a.instance=? AND a.kind=c.kind AND a.asset_id=c.id
) AS assets`

// targetPairArgs builds the bind list for catalog statements that repeat the
// workspace target once per placeholder. Both dialects bind plain ? in text
// order, so the order produced here IS the binding: a call site that assembles
// the pairs by hand can silently swap cluster and instance without any SQL
// error, which is exactly the failure mode the ?N to ? rewrite introduced.
// Every catalog statement therefore goes through this one constructor, and
// gateway_mysql_binding_order_test.go pins both its order and its call sites.
func targetPairArgs(cluster, instance string, pairs int, extra ...any) []any {
	args := make([]any, 0, pairs*2+len(extra))
	for i := 0; i < pairs; i++ {
		args = append(args, cluster, instance)
	}
	return append(args, extra...)
}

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
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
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
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	writeJSONHTTP(w, result)
}

// The directory query below applies the caller’s current grants.

// The catalog repeats the target pair once per placeholder, in text order;
// both dialects bind plain ? in that same order. targetPairArgs owns that
// order so the call site cannot swap cluster and instance by accident.
