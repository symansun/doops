package server

import (
	"context"

	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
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

func monitorID(s string) bool {
	return inventoryKeyPattern.MatchString(s) && agentserver.InventoryMetadata(s)
}
func monitorErr(status int, code string) error { return inventoryFailure{status, code} }
func monitorValidAsset(a monitorAsset) bool {
	return monitorKinds[a.Type] && monitorID(a.AssetID) && (a.Namespace == "" || agentserver.InventoryNamespacePattern.MatchString(a.Namespace))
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

type assetMonitorStore interface {
	ReadAssetMonitor(ctx context.Context, auth TokenAuth, q url.Values) (any, error)
	AuthorizeAssetMonitor(ctx context.Context, auth TokenAuth, req monitorRequest, admin bool) error
	CommitAssetMonitorAction(ctx context.Context, auth TokenAuth, req monitorRequest, samples []monitorInput, origin string, auditID int64) (map[string]any, bool, error)
}

func resolveAssetMonitorStore(h *GatewayHub) assetMonitorStore {
	rt := hubRuntimeStore(h)
	if ms, ok := rt.(assetMonitorStore); ok {
		return ms
	}

	return nil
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
		writeStoreUnsupported(w, "asset_monitor_backend_unsupported")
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
		agentserver.WriteDoopsError(w, e.status, "", agentserver.DoopsErrorResponse{Error: e.code, Code: e.code, Message: e.code})
		return
	}
	agentserver.WriteJSONHTTP(w, result)
}
func (h *GatewayHub) changeAssetMonitor(ctx context.Context, store assetMonitorStore, auth TokenAuth, req monitorRequest) (any, error) {
	if req.Action == "collect" {
		return nil, monitorErr(400, "native_collect_removed")
	}
	if req.Action != "ingest" && req.Action != "rule" && req.Action != "delete_rule" {
		return nil, monitorErr(400, "invalid_monitor_action")
	}
	// External assertions and rule edits require a platform administrator.
	// Target metric collection runs exclusively through Skill-First POST /v1/monitor/runs.
	if err := store.AuthorizeAssetMonitor(ctx, auth, req, true); err != nil {
		return nil, err
	}
	session := "monitor-" + agentserver.RandomHex(10)
	id, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance, Action: GatewayAction("asset_monitor:" + req.Action), Session: session}.withAuth(auth))
	if err != nil {
		return nil, err
	}
	result, err := h.applyAssetMonitor(ctx, store, auth, req, id)
	if err != nil {
		if auditErr := h.targetStore.FinishAudit(id, AuditFinish{Status: "error", Error: "asset_monitor_request_failed"}); auditErr != nil {
			return nil, auditErr
		}
	}
	return result, err
}
func (h *GatewayHub) applyAssetMonitor(ctx context.Context, store assetMonitorStore, auth TokenAuth, req monitorRequest, audit int64) (any, error) {
	samples := req.Samples
	origin := "exporter"
	switch req.Action {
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
	out, hasEvents, err := store.CommitAssetMonitorAction(ctx, auth, req, samples, origin, audit)
	if err != nil {
		return nil, err
	}
	if hasEvents && h.webhook != nil {
		h.webhook.Wake()
	}
	return out, nil
}
