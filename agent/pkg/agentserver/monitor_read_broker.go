package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	MonitorReadMCPToolName   = "monitor_read"
	GatewayMonitorReadMethod = "gateway/monitor/read"
)

var monitorReadOperations = []string{"runs", "run_detail", "overview"}

type MonitorReadRequest struct {
	Operation        string `json:"operation"`
	RunID            string `json:"run_id,omitempty"`
	Query            string `json:"query,omitempty"`
	ScheduleID       string `json:"schedule_id,omitempty"`
	Skill            string `json:"skill,omitempty"`
	Status           string `json:"status,omitempty"`
	Cluster          string `json:"cluster,omitempty"`
	Instance         string `json:"instance,omitempty"`
	Kind             string `json:"kind,omitempty"`
	Tag              string `json:"tag,omitempty"`
	Range            string `json:"range,omitempty"`
	IncludeMarkdown  bool   `json:"include_markdown,omitempty"`
	IncludeResources bool   `json:"include_resources,omitempty"`
	Offset           int    `json:"offset,omitempty"`
	Limit            int    `json:"limit,omitempty"`
	BeforeStartedMs  int64  `json:"before_ms,omitempty"`
	BeforeID         string `json:"before_id,omitempty"`
}

type localMonitorReadBrokerRequest struct {
	SessionID string `json:"session_id"`
	MonitorReadRequest
}

type GatewayReverseMonitorReadParams struct {
	SearchToken string `json:"search_token"`
	MonitorReadRequest
}

func monitorReadMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        MonitorReadMCPToolName,
		"description": "Read-only access to DoOps monitoring overview, recent inspection runs, alerts, and detailed per-host inspection findings (checks, reasons, redacted artifact summaries) within the current logged-in user's authorized scope. Never returns secret payloads.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"operation": map[string]interface{}{
					"type":        "string",
					"enum":        monitorReadOperations,
					"description": "Read operation: 'runs' lists recent inspection runs, 'run_detail' fetches findings for one run_id (optionally filtered by query), 'overview' returns a compact resource/health overview with status_breakdown and top abnormal samples (never dumps all resources unless include_resources=true).",
				},
				"run_id": map[string]interface{}{
					"type":        "string",
					"description": "Inspection run ID (required for operation='run_detail').",
				},
				"query": map[string]interface{}{
					"type":        "string",
					"description": "Optional substring filter (matches asset_id, asset_name, IP, strategy, reason, or check name/detail) for operation='run_detail'.",
				},
				"schedule_id": map[string]interface{}{
					"type":        "string",
					"description": "Optional schedule ID filter for operation='runs'.",
				},
				"skill": map[string]interface{}{
					"type":        "string",
					"description": "Optional skill slug filter for operation='runs' (e.g. host-security).",
				},
				"status": map[string]interface{}{
					"type":        "string",
					"description": "Optional status filter (e.g. failed, warning, pass, running).",
				},
				"cluster": map[string]interface{}{
					"type":        "string",
					"description": "Optional cluster filter.",
				},
				"instance": map[string]interface{}{
					"type":        "string",
					"description": "Optional instance filter (used with cluster for operation='runs').",
				},
				"kind": map[string]interface{}{
					"type":        "string",
					"description": "Optional asset kind filter for operation='overview' (vm, physical, k8s, container, app, database).",
				},
				"tag": map[string]interface{}{
					"type":        "string",
					"description": "Optional tag filter for operation='overview'.",
				},
				"range": map[string]interface{}{
					"type":        "string",
					"description": "Optional time range for operation='overview' (1h, 6h, 24h, 7d; default 24h).",
				},
				"include_markdown": map[string]interface{}{
					"type":        "boolean",
					"description": "For operation='run_detail', include redacted markdown report snippet (capped per item).",
				},
				"include_resources": map[string]interface{}{
					"type":        "boolean",
					"description": "For operation='overview', include a paginated slice of compact resource snapshots (filtered by optional status/query). Defaults to false to avoid oversized truncated payloads.",
				},
				"offset": map[string]interface{}{
					"type":        "integer",
					"description": "Optional zero-based offset for paginated runs, run_detail items, or overview resources (with include_resources=true).",
				},
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum number of runs or matched items to return (default 50, max 500).",
				},
				"before_ms": map[string]interface{}{
					"type":        "integer",
					"description": "Optional cursor timestamp (started_at_ms) for paging older runs in operation='runs'.",
				},
				"before_id": map[string]interface{}{
					"type":        "string",
					"description": "Optional cursor run ID paired with before_ms for operation='runs'.",
				},
			},
			"required": []string{"operation"},
		},
	}
}

func handleLocalMonitorReadBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localMonitorReadBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid monitor read broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	InventorySearchBroker.Lock()
	binding, ok := InventorySearchBroker.BySession[sessionID]
	InventorySearchBroker.Unlock()
	if !ok || binding.SearchToken == "" || binding.CallGateway == nil {
		http.Error(w, "monitor_read_unavailable: no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.CallGateway(ctx, GatewayMonitorReadMethod, GatewayReverseMonitorReadParams{
		SearchToken:        binding.SearchToken,
		MonitorReadRequest: req.MonitorReadRequest,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalMonitorReadBroker(ctx context.Context, boundSessionID string, req MonitorReadRequest) (json.RawMessage, error) {
	sockPath := InventorySearchSocketPath()
	client := &http.Client{
		Timeout: 22 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localMonitorReadBrokerRequest{
		SessionID:          boundSessionID,
		MonitorReadRequest: req,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://monitor-read.local/monitor-read", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("monitor_read_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("monitor_read_failed (HTTP %d)", resp.StatusCode)
		}
		return nil, errors.New(msg)
	}
	return json.RawMessage(body), nil
}

func HandleMonitorReadMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req MonitorReadRequest
	if err := json.Unmarshal(rawArgs, &req); err != nil {
		return "", fmt.Errorf("invalid monitor_read params: %w", err)
	}
	req.Operation = strings.ToLower(strings.TrimSpace(req.Operation))
	if req.Operation == "" {
		return "", errors.New("monitor_read requires operation (runs, run_detail, overview)")
	}
	raw, err := callLocalMonitorReadBroker(ctx, boundSessionID, req)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
