package server

import (
	"context"
	"database/sql"
	"net/http"
)

type clusterProfileStore interface {
	ListClusterProfiles(ctx context.Context, auth TokenAuth) ([]clusterProfile, error)
	MutateClusterProfile(ctx context.Context, auth TokenAuth, op string, profile clusterProfile, cluster, instance, verified string) error
}

type sqlClusterProfileStore struct {
	s *GatewayStore
}

func resolveClusterProfileStore(h *GatewayHub) clusterProfileStore {
	rt := hubRuntimeStore(h)
	if cp, ok := rt.(clusterProfileStore); ok {
		return cp
	}
	if h != nil && h.store != nil {
		return sqlClusterProfileStore{s: h.store}
	}
	if sqlStore, ok := rt.(*GatewayStore); ok && sqlStore != nil {
		return sqlClusterProfileStore{s: sqlStore}
	}
	return nil
}

func (r sqlClusterProfileStore) ListClusterProfiles(ctx context.Context, a TokenAuth) ([]clusterProfile, error) {
	tx, e := r.s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	actor, e := resolveInventoryActor(ctx, tx, a)
	if e != nil {
		return nil, e
	}
	visSQL, visArgs := profileVisiblePredicate(actor, a.UserID)
	rows, e := tx.QueryContext(ctx, "SELECT m.asset_id,m.name,m.environment,m.contact,m.revision FROM inventory_cluster_profiles m WHERE "+visSQL+" ORDER BY m.name,m.asset_id", visArgs...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []clusterProfile{}
	for rows.Next() {
		var p clusterProfile
		if e = rows.Scan(&p.ID, &p.Name, &p.Environment, &p.Contact, &p.Revision); e != nil {
			break
		}
		out = append(out, p)
	}
	if e == nil {
		e = rows.Err()
	}
	if e != nil {
		return nil, e
	}
	return out, nil
}

func (r sqlClusterProfileStore) MutateClusterProfile(ctx context.Context, a TokenAuth, op string, profile clusterProfile, cluster, instance, verified string) error {
	return r.s.catalogChange(ctx, a, "cluster_profile:"+op, func(tx *sql.Tx) error {
		if op == "create" {
			_, e := tx.Exec("INSERT INTO inventory_cluster_profiles(asset_id,name,environment,contact,created_by,revision) VALUES(?,?,?,?,?,1)", profile.ID, profile.Name, profile.Environment, profile.Contact, a.UserID)
			return e
		}
		actor, e := resolveInventoryActor(ctx, tx, a)
		if e != nil {
			return e
		}
		var count int
		var outside bool
		pred, predArgs := actor.targetPredicate("s.cluster", "s.instance")
		qArgs := append([]any{profile.ID}, append(predArgs, profile.ID)...)
		e = tx.QueryRowContext(ctx, "SELECT COUNT(*), EXISTS(SELECT 1 FROM cluster_inventory_sources s WHERE s.asset_id=? AND NOT ("+pred+")) FROM cluster_inventory_sources WHERE asset_id=?", qArgs...).Scan(&count, &outside)
		if e != nil {
			return e
		}
		if outside {
			return assetIssue(403, "inventory_forbidden")
		}
		var rev int64
		var owner string
		e = tx.QueryRow("SELECT revision,created_by FROM inventory_cluster_profiles WHERE asset_id=?", profile.ID).Scan(&rev, &owner)
		if e != nil && e != sql.ErrNoRows {
			return e
		}
		if rev != profile.Revision || count == 0 && (owner == "" || owner != a.UserID) {
			return assetIssue(409, "record_conflict")
		}
		switch op {
		case "update":
			_, e = tx.Exec(gatewayUpsertSQL(gatewayUpsert{insert: "INSERT INTO inventory_cluster_profiles(asset_id,name,environment,contact,created_by,revision) VALUES(?,?,?,?,?,1)", target: []string{"asset_id"}, set: []string{"name=excluded.name", "environment=excluded.environment", "contact=excluded.contact", "revision=revision+1"}}), profile.ID, profile.Name, profile.Environment, profile.Contact, a.UserID)
			if e == nil {
				_, e = tx.Exec("UPDATE cluster_inventory_sources SET name=? WHERE asset_id=?", profile.Name, profile.ID)
			}
			return e
		case "delete":
			if count != 0 {
				return assetIssue(409, "asset_has_sources")
			}
			_, e = tx.Exec("DELETE FROM inventory_cluster_profiles WHERE asset_id=?", profile.ID)
			return e
		case "unlink":
			if !monitorID(cluster) || !monitorID(instance) || verified == "" {
				return assetIssue(400, "invalid_record")
			}
			if e = authorizeInventory(ctx, tx, a, inventoryRequest{Action: "import", Cluster: cluster, Instance: instance}); e != nil {
				if _, ok := e.(inventoryFailure); ok {
					return assetIssue(403, "inventory_forbidden")
				}
				return e
			}
			var name string
			if e = tx.QueryRow("SELECT name FROM cluster_inventory_sources WHERE asset_id=? AND cluster=? AND instance=? AND verified_at=?", profile.ID, cluster, instance, verified).Scan(&name); e == sql.ErrNoRows {
				return assetIssue(409, "record_conflict")
			} else if e != nil {
				return e
			}
			var used bool
			if e = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM inventory_node_links WHERE cluster=? AND instance=?) OR EXISTS(SELECT 1 FROM inventory_business_deployments WHERE cluster=? AND instance=?) OR EXISTS(SELECT 1 FROM inventory_agent_assets WHERE kind='cluster' AND asset_id=?)", cluster, instance, cluster, instance, profile.ID).Scan(&used); e != nil {
				return e
			}
			if used {
				return assetIssue(409, "cluster_source_in_use")
			}
			if count == 1 && owner == "" {
				if _, e = tx.Exec("INSERT INTO inventory_cluster_profiles(asset_id,name,environment,contact,created_by,revision) VALUES(?,?, '', '',?,1)", profile.ID, name, a.UserID); e != nil {
					return e
				}
			}
			if _, e = tx.Exec("DELETE FROM cluster_inventory_namespaces WHERE cluster=? AND instance=?", cluster, instance); e != nil {
				return e
			}
			_, e = tx.Exec("DELETE FROM cluster_inventory_sources WHERE cluster=? AND instance=?", cluster, instance)
			return e
		}
		return assetIssue(400, "invalid_record")
	})
}

type clusterProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Contact     string `json:"contact"`
	Revision    int64  `json:"revision"`
}

// A pending profile is private. Once imported, its audience is derived only from
// the existing source grants. Editing a shared name requires access to every source.
func profileVisiblePredicate(actor inventoryActor, userID string) (string, []any) {
	if !actor.active {
		return "0=1", nil
	}
	if actor.isAdmin {
		return "((NOT EXISTS(SELECT 1 FROM cluster_inventory_sources s WHERE s.asset_id=m.asset_id) AND m.created_by=?) OR EXISTS(SELECT 1 FROM cluster_inventory_sources s WHERE s.asset_id=m.asset_id))", []any{userID}
	}
	return "((NOT EXISTS(SELECT 1 FROM cluster_inventory_sources s WHERE s.asset_id=m.asset_id) AND m.created_by=?) OR EXISTS(SELECT 1 FROM cluster_inventory_sources s JOIN grants g ON g.user_id=? AND g.cluster IN ('*',s.cluster) AND g.instance IN ('*',s.instance) WHERE s.asset_id=m.asset_id))", []any{userID, userID}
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
		req.ID = "k-" + randomHex(12)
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
