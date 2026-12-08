package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/user/doops/agent/api"
)

const monitorGap = 5 * time.Minute

var monitorUnits = map[string]string{
	"cpu": "cores", "memory": "bytes", "memory_limit": "bytes", "gpu": "%", "network": "bytes/s",
	"requests": "req/s", "response_time_ms": "ms", "active_connections": "connections", "error_rate": "%",
	"db_tps": "tx/s", "db_lock_waits": "waits",
	"storage": "bytes", "storage_total": "bytes", "storage_available": "bytes",
	"disk_read_iops": "ops/s", "disk_write_iops": "ops/s",
	"disk_read_bytes_per_second": "bytes/s", "disk_write_bytes_per_second": "bytes/s",
	"disk_read_latency_ms": "ms", "disk_write_latency_ms": "ms",
}
var monitorKinds = map[string]bool{"machine": true, "os": true, "kernel": true, "process": true, "container": true, "app": true, "database": true, "namespace": true}
var monitorOrigins = map[string]bool{"k8s_top": true, "agent_host": true, "container_stats": true, "app_probe": true, "exporter": true}
var monitorRanges = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

type monitorAsset struct {
	Type      string `json:"type"`
	AssetID   string `json:"asset_id"`
	Namespace string `json:"namespace"`
	Origin    string `json:"origin"`
}
type monitorPoint struct {
	At     int64    `json:"at_ms"`
	Status string   `json:"status"`
	Value  *float64 `json:"value"`
}

var monitorGPUUUID = regexp.MustCompile(`^GPU-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var monitorInterface = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
var monitorDisk = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

func validMonitorDevice(metric, device string) bool {
	if strings.HasPrefix(metric, "disk_") {
		return monitorDisk.MatchString(device)
	}
	switch metric {
	case "gpu":
		return monitorGPUUUID.MatchString(device)
	case "network":
		return device == "" || monitorInterface.MatchString(device)
	case "storage", "storage_total", "storage_available":
		if device == "" {
			return metric == "storage"
		}
		return len(device) < 4096 && path.IsAbs(device) && path.Clean(device) == device && strings.IndexFunc(device, unicode.IsControl) < 0
	default:
		return device == ""
	}
}

type monitorInput struct {
	DeviceID string `json:"device_id,omitempty"`
	monitorAsset
	Metric string `json:"metric"`
	Unit   string `json:"unit"`
	monitorPoint
}
type monitorRule struct {
	Threshold *float64 `json:"threshold"`
	Duration  int      `json:"duration_seconds"`
}
type monitorRequest struct {
	DeviceID  string `json:"device_id,omitempty"`
	Action    string `json:"action"`
	Mode      string `json:"mode,omitempty"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
	ClusterID string `json:"cluster_id,omitempty"`
	monitorAsset
	Metric string `json:"metric"`
	monitorRule
	Samples []monitorInput `json:"samples"`
}

func monitorID(s string) bool                  { return inventoryKeyPattern.MatchString(s) && inventoryMetadata(s) }
func monitorErr(status int, code string) error { return inventoryFailure{status, code} }
func monitorValidAsset(a monitorAsset) bool {
	return monitorKinds[a.Type] && monitorID(a.AssetID) && (a.Namespace == "" || inventoryNamespacePattern.MatchString(a.Namespace))
}
func monitorValidValue(metric string, v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && ((metric != "gpu" && metric != "error_rate") || v <= 100)
}
func (p monitorInput) valid(now time.Time) bool {
	if !validMonitorDevice(p.Metric, p.DeviceID) || !monitorValidAsset(p.monitorAsset) || monitorUnits[p.Metric] == "" || p.Unit != monitorUnits[p.Metric] || p.At <= 0 || p.At > now.UnixMilli() {
		return false
	}
	if strings.HasPrefix(p.Metric, "disk_") && (p.Type != "machine" || p.Namespace != "") {
		return false
	}
	if p.Metric == "memory_limit" && p.Type != "container" {
		return false
	}
	if strings.HasPrefix(p.Metric, "db_") && p.Type != "database" {
		return false
	}
	switch p.Status {
	case "ok":
		return p.Value != nil && monitorValidValue(p.Metric, *p.Value)
	case "missing", "not_applicable":
		return p.Value == nil
	}
	return false
}

// Authentication and exact target authorization run inside each read/write transaction.
// An optional inventory asset ID further restricts the target; it never grants access.
func (req monitorRequest) authorize(ctx context.Context, tx *sql.Tx, auth TokenAuth, admin bool) error {
	if !monitorID(req.Cluster) || !monitorID(req.Instance) || (req.ClusterID != "" && !monitorID(req.ClusterID)) {
		return monitorErr(400, "invalid_monitor_target")
	}
	action := "discover"
	if admin {
		action = "import"
	}
	if err := authorizeInventory(ctx, tx, auth, inventoryRequest{Action: action, Cluster: req.Cluster, Instance: req.Instance}); err != nil {
		return err
	}
	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_status WHERE cluster=? AND instance=? AND (?='' OR archived_at=''))`, req.Cluster, req.Instance, req.Action).Scan(&known); err != nil {
		return err
	}
	if !known {
		return monitorErr(404, "monitor_target_unknown")
	}
	if req.ClusterID != "" {
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cluster_inventory_sources WHERE cluster=? AND instance=? AND asset_id=?)`, req.Cluster, req.Instance, req.ClusterID).Scan(&bound); err != nil {
			return err
		}
		if !bound {
			return monitorErr(403, "monitor_source_outside_cluster")
		}
	}
	return nil
}

type assetMonitorStore interface {
	ReadAssetMonitor(ctx context.Context, auth TokenAuth, q url.Values) (any, error)
	AuthorizeAssetMonitor(ctx context.Context, auth TokenAuth, req monitorRequest, admin bool) error
	ResolveHostAssetID(ctx context.Context, cluster, instance string) string
	ListAppProbeTargets(ctx context.Context, cluster, instance string) []api.AppProbeTarget
	CommitAssetMonitorAction(ctx context.Context, auth TokenAuth, req monitorRequest, native bool, samples []monitorInput, origin, runtimeName string, generation uint64, auditID int64) (map[string]any, bool, error)
}

type sqlAssetMonitorStore struct {
	s *GatewayStore
}

func resolveAssetMonitorStore(h *GatewayHub) assetMonitorStore {
	rt := hubRuntimeStore(h)
	if ms, ok := rt.(assetMonitorStore); ok {
		return ms
	}
	if h != nil && h.store != nil {
		return sqlAssetMonitorStore{s: h.store}
	}
	if sqlStore, ok := rt.(*GatewayStore); ok && sqlStore != nil {
		return sqlAssetMonitorStore{s: sqlStore}
	}
	return nil
}

func (r sqlAssetMonitorStore) ReadAssetMonitor(ctx context.Context, auth TokenAuth, q url.Values) (any, error) {
	return r.s.readAssetMonitor(ctx, auth, q)
}

func (r sqlAssetMonitorStore) AuthorizeAssetMonitor(ctx context.Context, auth TokenAuth, req monitorRequest, admin bool) error {
	pre, err := r.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	err = req.authorize(ctx, pre, auth, admin)
	_ = pre.Rollback()
	return err
}

func (r sqlAssetMonitorStore) ResolveHostAssetID(ctx context.Context, cluster, instance string) string {
	var assetID string
	_ = r.s.db.QueryRowContext(ctx,
		`SELECT asset_id FROM inventory_machines WHERE cluster=? AND instance=? ORDER BY kind='vm' DESC, asset_id LIMIT 1`,
		cluster, instance).Scan(&assetID)
	if monitorID(assetID) {
		return assetID
	}
	return instance
}

func (r sqlAssetMonitorStore) ListAppProbeTargets(ctx context.Context, cluster, instance string) []api.AppProbeTarget {
	targets := []api.AppProbeTarget{}
	rows, err := r.s.db.QueryContext(ctx,
		`SELECT name, details FROM inventory_resource_catalog WHERE kind='website' AND cluster=? AND instance=? ORDER BY id LIMIT 32`,
		cluster, instance)
	if err != nil {
		return targets
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var rawDetails []byte
		if rows.Scan(&name, &rawDetails) != nil {
			continue
		}
		var d map[string]string
		if json.Unmarshal(rawDetails, &d) != nil {
			continue
		}
		scheme, domain, p := d["scheme"], d["domain"], d["path"]
		if (scheme != "http" && scheme != "https") || !catalogHost(domain) || !strings.HasPrefix(p, "/") {
			continue
		}
		assetID := domain
		if !monitorID(assetID) {
			if monitorID(name) {
				assetID = name
			} else {
				continue
			}
		}
		targets = append(targets, api.AppProbeTarget{AssetID: assetID, URL: scheme + "://" + domain + p})
	}
	return targets
}

func (r sqlAssetMonitorStore) CommitAssetMonitorAction(
	ctx context.Context,
	auth TokenAuth,
	req monitorRequest,
	native bool,
	samples []monitorInput,
	origin, runtimeName string,
	generation uint64,
	auditID int64,
) (map[string]any, bool, error) {
	tx, err := r.s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE audit_events SET status='executing' WHERE id=?`, auditID); err != nil {
		return nil, false, err
	}
	if err = req.authorize(ctx, tx, auth, !native); err != nil {
		return nil, false, err
	}
	if native {
		var online bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_status WHERE cluster=? AND instance=? AND generation=? AND status='online')`, req.Cluster, req.Instance, generation).Scan(&online); err != nil {
			return nil, false, err
		}
		if !online {
			return nil, false, monitorErr(409, "monitor_target_changed")
		}
	}
	now := time.Now()
	var events []PlatformEvent
	switch req.Action {
	case "rule":
		events, err = saveMonitorRule(tx, req, now.UnixMilli(), auth.UserID)
	case "delete_rule":
		events, err = deleteMonitorRule(tx, req, now.UnixMilli(), auth.UserID)
	default:
		for _, p := range samples {
			var pointEvents []PlatformEvent
			pointEvents, err = storeMonitorPoint(ctx, tx, req, p, origin, auth.UserID)
			events = append(events, pointEvents...)
			if err != nil {
				break
			}
		}
		if err == nil && native && len(samples) > 0 {
			collectMode := req.Mode
			if collectMode == "" {
				collectMode = "k8s_pods"
			}
			err = bridgeNativeMonitorCollectToSnapshots(ctx, tx, req, collectMode, samples, runtimeName)
		}
	}
	if err != nil {
		return nil, false, err
	}
	for _, ev := range events {
		if _, _, err = enqueuePlatformEventTx(ctx, tx, ev); err != nil {
			return nil, false, err
		}
	}
	if err = finishAuditWith(tx, auditID, AuditFinish{Status: "success"}); err != nil {
		return nil, false, err
	}
	out := map[string]any{"action": req.Action, "accepted": len(samples)}
	if runtimeName != "" {
		out["runtime"] = runtimeName
	}
	if err = tx.Commit(); err != nil {
		return nil, false, err
	}
	return out, len(events) > 0, nil
}

func (h *GatewayHub) HandleAssetMonitor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveAssetMonitorStore(h)
	if store == nil {
		writeSQLStoreUnsupported(w, "asset_monitor_backend_unsupported")
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		result, err = store.ReadAssetMonitor(r.Context(), auth, r.URL.Query())
	case http.MethodPost:
		var req monitorRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			err = monitorErr(400, "invalid_monitor_json")
		} else {
			result, err = h.changeAssetMonitor(r.Context(), store, auth, req)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		err = monitorErr(405, "method_not_allowed")
	}
	if err != nil {
		e := inventoryFailure{503, "asset_monitor_unavailable"}
		var known inventoryFailure
		if errors.As(err, &known) {
			e = known
		} else {
			log.Printf("[gateway] asset monitor %s internal error: %v", r.Method, err)
		}
		writeDoopsError(w, e.status, "", doopsErrorResponse{Error: e.code, Code: e.code, Message: e.code})
		return
	}
	writeJSONHTTP(w, result)
}
func (h *GatewayHub) changeAssetMonitor(ctx context.Context, store assetMonitorStore, auth TokenAuth, req monitorRequest) (any, error) {
	native := req.Action == "collect"
	if !native && req.Action != "ingest" && req.Action != "rule" && req.Action != "delete_rule" {
		return nil, monitorErr(400, "invalid_monitor_action")
	}
	// External assertions and rule edits require a platform administrator. A target reader
	// may trigger only the fixed, server-selected Agent collection with no caller samples.
	if err := store.AuthorizeAssetMonitor(ctx, auth, req, !native); err != nil {
		return nil, err
	}
	session := "monitor-" + randomHex(10)
	id, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance, Action: GatewayAction("asset_monitor:" + req.Action), Session: session}.withAuth(auth))
	if err != nil {
		return nil, err
	}
	result, err := h.applyAssetMonitor(ctx, store, auth, req, session, id)
	if err != nil {
		if auditErr := h.targetStore.FinishAudit(id, AuditFinish{Status: "error", Error: "asset_monitor_request_failed"}); auditErr != nil {
			return nil, auditErr
		}
	}
	return result, err
}
func (h *GatewayHub) applyAssetMonitor(ctx context.Context, store assetMonitorStore, auth TokenAuth, req monitorRequest, session string, audit int64) (any, error) {
	native := req.Action == "collect"
	samples := req.Samples
	origin := "exporter"
	runtimeName := ""
	var generation uint64
	switch req.Action {
	case "collect":
		mode := req.Mode
		if mode == "" {
			mode = "k8s_pods"
		}
		if samples != nil || req.Type != "" || req.Origin != "" || req.Metric != "" || req.DeviceID != "" || req.Threshold != nil || req.Duration != 0 {
			return nil, monitorErr(400, "invalid_monitor_collection")
		}
		switch mode {
		case "k8s_pods":
			if !inventoryNamespacePattern.MatchString(req.Namespace) || req.AssetID != "" {
				return nil, monitorErr(400, "invalid_monitor_collection")
			}
		case "host":
			if req.Namespace != "" || (req.AssetID != "" && !monitorID(req.AssetID)) {
				return nil, monitorErr(400, "invalid_monitor_collection")
			}
		case "containers", "apps":
			if req.Namespace != "" || req.AssetID != "" {
				return nil, monitorErr(400, "invalid_monitor_collection")
			}
		default:
			return nil, monitorErr(400, "invalid_monitor_collection")
		}
		agent := h.getAgent(req.Cluster, req.Instance)
		if agent == nil {
			return nil, monitorErr(503, "target_offline")
		}
		generation = agent.Generation
		var err error
		switch mode {
		case "k8s_pods":
			samples, err = h.collectMonitorPods(ctx, auth, req, session)
			origin = "k8s_top"
		case "host":
			samples, err = h.collectMonitorHost(ctx, auth, req, session)
			origin = "agent_host"
		case "containers":
			samples, runtimeName, err = h.collectMonitorContainers(ctx, auth, req, session)
			origin = "container_stats"
		case "apps":
			samples, err = h.collectMonitorApps(ctx, auth, req, session)
			origin = "app_probe"
		}
		if err != nil {
			return nil, err
		}
	case "ingest":
		if req.Mode != "" || len(samples) == 0 || len(samples) > 4096 || req.monitorAsset != (monitorAsset{}) || req.Metric != "" || req.DeviceID != "" || req.Threshold != nil || req.Duration != 0 {
			return nil, monitorErr(400, "invalid_monitor_batch")
		}
	case "rule":
		if req.Mode != "" || samples != nil || !validMonitorDevice(req.Metric, req.DeviceID) || !monitorValidAsset(req.monitorAsset) || !monitorOrigins[req.Origin] || monitorUnits[req.Metric] == "" || req.Threshold == nil || !monitorValidValue(req.Metric, *req.Threshold) || req.Duration < 1 || req.Duration > 604800 {
			return nil, monitorErr(400, "invalid_monitor_rule")
		}
	case "delete_rule":
		if req.Mode != "" || samples != nil || req.Threshold != nil || req.Duration != 0 || !validMonitorDevice(req.Metric, req.DeviceID) || !monitorValidAsset(req.monitorAsset) || !monitorOrigins[req.Origin] || monitorUnits[req.Metric] == "" {
			return nil, monitorErr(400, "invalid_monitor_rule")
		}
	}
	now := time.Now()
	for _, p := range samples {
		if p.Origin != "" || !p.valid(now) {
			return nil, monitorErr(400, "invalid_monitor_sample")
		}
	}
	out, hasEvents, err := store.CommitAssetMonitorAction(ctx, auth, req, native, samples, origin, runtimeName, generation, audit)
	if err != nil {
		return nil, err
	}
	if hasEvents && h.webhook != nil {
		h.webhook.Wake()
	}
	return out, nil
}
