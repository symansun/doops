package server

import (
	"context"
	"database/sql"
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

type sqlClusterInventoryStore struct {
	s *GatewayStore
}

func resolveClusterInventoryStore(h *GatewayHub) clusterInventoryStore {
	rt := hubRuntimeStore(h)
	if cs, ok := rt.(clusterInventoryStore); ok {
		return cs
	}
	if h != nil && h.store != nil {
		return sqlClusterInventoryStore{s: h.store}
	}
	if sqlStore, ok := rt.(*GatewayStore); ok && sqlStore != nil {
		return sqlClusterInventoryStore{s: sqlStore}
	}
	return nil
}

func (r sqlClusterInventoryStore) ListInventoryClusters(ctx context.Context, auth TokenAuth) ([]inventoryCluster, error) {
	return r.s.listInventoryClusters(ctx, auth)
}

func (r sqlClusterInventoryStore) AuthorizeClusterImport(ctx context.Context, auth TokenAuth, req inventoryRequest) error {
	return authorizeInventory(ctx, r.s.db, auth, req)
}

func (r sqlClusterInventoryStore) CommitClusterImport(ctx context.Context, auth TokenAuth, req inventoryRequest, agentGeneration uint64, namespaces []inventoryNamespace, auditID int64) (inventoryCluster, error) {
	scope := "list_namespaces"
	if req.Namespace != "" {
		scope = "list_pods"
	}
	row := inventoryCluster{
		AssetID: req.AssetID, Name: req.Name, Cluster: req.Cluster, Instance: req.Instance,
		Scope: scope, VerifiedBy: auth.UserID, Status: "online",
	}
	tx, err := r.s.db.BeginTx(ctx, nil)
	if err != nil {
		return row, err
	}
	defer tx.Rollback()
	if err := authorizeInventory(ctx, tx, auth, req); err != nil {
		return row, err
	}
	var online bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_status WHERE cluster=? AND instance=? AND status='online' AND generation=?)`, req.Cluster, req.Instance, agentGeneration).Scan(&online); err != nil {
		return row, err
	}
	if !online {
		return row, inventoryFailure{503, "target_connection_changed"}
	}
	row.VerifiedAt = formatTime(time.Now())
	for i := range namespaces {
		namespaces[i].Scope, namespaces[i].VerifiedAt, namespaces[i].VerifiedBy = row.Scope, row.VerifiedAt, row.VerifiedBy
		if row.Scope == "list_namespaces" {
			namespaces[i].NamespaceObservedAt = row.VerifiedAt
		} else {
			namespaces[i].PodsListedAt = row.VerifiedAt
		}
	}
	row.Namespaces = namespaces
	if req.Action == "import" || req.Action == "attach" {
		if err := saveInventoryObservation(tx, row); err != nil {
			return row, err
		}
	}
	if err := finishAuditWith(tx, auditID, AuditFinish{Status: "success"}); err != nil {
		return row, err
	}
	if err := tx.Commit(); err != nil {
		return row, err
	}
	return row, nil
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

// inventoryTokenFreshSQL renders the token-expiry guard of inventoryGrants for
// the live store dialect: an empty expires_at never expires, otherwise the
// stored RFC3339 text must be strictly newer than the database clock.
func inventoryTokenFreshSQL(dialect gatewaySQLDialect) string {
	return inventoryTokenFreshAt(dialect, gatewayEpochNowFor(dialect))
}

// inventoryTokenFreshAt takes the clock as an SQL expression so a test can pin
// it to a fixed second. The comparison is a strict greater-than on integer
// epoch seconds, so a token whose expires_at falls in the current second is
// already expired: truncating a fractional second can only shorten a token's
// life, never extend it, which keeps an authorization guard fail-closed.
func inventoryTokenFreshAt(dialect gatewaySQLDialect, clock string) string {
	return "(t.expires_at='' OR " + gatewayEpochSecondsFor(dialect, "t.expires_at") + " > " + clock + ")"
}

type inventoryRowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// inventoryActor is the authenticated caller's authority resolved once inside
// the active transaction/snapshot without a WITH CTE, so every inventory query
// runs identically on SQLite, MySQL 5.7, and MySQL 8.0/8.4.
type inventoryActor struct {
	active  bool
	isAdmin bool
	userID  string
}

func inventoryActorSQL(dialect gatewaySQLDialect) string {
	return `SELECT u.is_admin FROM users u JOIN tokens t ON t.user_id=u.id
 WHERE u.id=? AND t.id=? AND t.kind='user' AND u.disabled=0 AND t.revoked_at=''
 AND ` + inventoryTokenFreshSQL(dialect)
}

func resolveInventoryActor(ctx context.Context, q inventoryRowQuerier, auth TokenAuth) (inventoryActor, error) {
	if strings.TrimSpace(auth.UserID) == "" {
		return inventoryActor{}, nil
	}
	var isAdmin bool
	var err error
	if strings.TrimSpace(auth.TokenID) == "" {
		err = q.QueryRowContext(ctx, `SELECT u.is_admin FROM users u WHERE u.id=? AND u.disabled=0`, auth.UserID).Scan(&isAdmin)
	} else {
		err = q.QueryRowContext(ctx, inventoryActorSQL(gatewayDialect()), auth.UserID, auth.TokenID).Scan(&isAdmin)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return inventoryActor{}, nil
	}
	if err != nil {
		return inventoryActor{}, err
	}
	return inventoryActor{active: true, isAdmin: isAdmin, userID: auth.UserID}, nil
}

func (a inventoryActor) targetPredicate(clusterExpr, instanceExpr string) (string, []any) {
	if !a.active {
		return "0=1", nil
	}
	if a.isAdmin {
		return "1=1", nil
	}
	return "EXISTS(SELECT 1 FROM grants g WHERE g.user_id=? AND " + targetGrantPredicate(gatewayDialect(), "g", clusterExpr, instanceExpr) + ")", []any{a.userID}
}

func (a inventoryActor) canUseTarget(ctx context.Context, q inventoryRowQuerier, cluster, instance string) (bool, error) {
	if !a.active {
		return false, nil
	}
	if a.isAdmin {
		return true, nil
	}
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM grants g WHERE g.user_id=? AND `+targetGrantPredicate(gatewayDialect(), "g", "?", "?")+`)`, a.userID, cluster, instance).Scan(&allowed)
	return allowed, err
}

// Resolve the same target authority as UserCanUseTarget within the caller's
// database snapshot. A platform admin resolves to the wildcard target grant.
// Retained as a dialect helper for unit tests; runtime queries use
// resolveInventoryActor so they require no WITH CTE on MySQL 5.7.
func inventoryGrantsSQL(dialect gatewaySQLDialect) string {
	return `WITH actor AS (
 SELECT u.id, u.is_admin FROM users u JOIN tokens t ON t.user_id=u.id
 WHERE u.id=? AND t.id=? AND t.kind='user' AND u.disabled=0 AND t.revoked_at=''
 AND ` + inventoryTokenFreshSQL(dialect) + `
), permitted AS (
 SELECT '*' AS cluster, '*' AS instance, is_admin FROM actor WHERE is_admin=1
 UNION ALL SELECT g.cluster, g.instance, a.is_admin FROM actor a JOIN grants g ON g.user_id=a.id WHERE a.is_admin=0
) `
}

func inventoryGrants() string { return inventoryGrantsSQL(gatewayDialect()) }

func authorizeInventory(ctx context.Context, q inventoryRowQuerier, auth TokenAuth, req inventoryRequest) error {
	actor, err := resolveInventoryActor(ctx, q, auth)
	if err != nil {
		return err
	}
	if !actor.active || (req.Action == "import" && !actor.isAdmin) {
		return inventoryFailure{403, "inventory_forbidden"}
	}
	allowed, err := actor.canUseTarget(ctx, q, req.Cluster, req.Instance)
	if err != nil {
		return err
	}
	if !allowed {
		return inventoryFailure{403, "inventory_forbidden"}
	}
	if req.Action == "attach" {
		// A grant lets the creator publish their own pending profile to that target,
		// never adopt another cluster, or broaden the sources of an existing one.
		err = q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM inventory_cluster_profiles WHERE asset_id=? AND name=? AND created_by=?) AND NOT EXISTS(SELECT 1 FROM cluster_inventory_sources WHERE asset_id=? OR (cluster=? AND instance=?))", req.AssetID, req.Name, auth.UserID, req.AssetID, req.Cluster, req.Instance).Scan(&allowed)
		if err != nil {
			return err
		}
		if !allowed {
			return inventoryFailure{409, "cluster_identity_conflict"}
		}
	}
	return nil
}
