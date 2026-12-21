package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
)

const (
	monitorReadMCPToolName   = "monitor_read"
	gatewayMonitorReadMethod = "gateway/monitor/read"
)

var monitorReadOperations = []string{"runs", "run_detail", "overview"}

type monitorReadRequest struct {
	Operation       string `json:"operation"`
	RunID           string `json:"run_id,omitempty"`
	Query           string `json:"query,omitempty"`
	ScheduleID      string `json:"schedule_id,omitempty"`
	Skill           string `json:"skill,omitempty"`
	Status          string `json:"status,omitempty"`
	Cluster         string `json:"cluster,omitempty"`
	Instance        string `json:"instance,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Tag             string `json:"tag,omitempty"`
	Range           string `json:"range,omitempty"`
	IncludeMarkdown bool   `json:"include_markdown,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

type localMonitorReadBrokerRequest struct {
	SessionID string `json:"session_id"`
	monitorReadRequest
}

type gatewayReverseMonitorReadParams struct {
	SearchToken string `json:"search_token"`
	monitorReadRequest
}

func monitorReadMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        monitorReadMCPToolName,
		"description": "Read-only access to DoOps monitoring overview, recent inspection runs, alerts, and detailed per-host inspection findings (checks, reasons, redacted artifact summaries) within the current logged-in user's authorized scope. Never returns secret payloads.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"operation": map[string]interface{}{
					"type":        "string",
					"enum":        monitorReadOperations,
					"description": "Read operation: 'runs' lists recent inspection runs, 'run_detail' fetches findings for one run_id (optionally filtered by query), 'overview' returns resource/health overview.",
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
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum number of runs or matched items to return (default 15, max 50).",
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
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		http.Error(w, "monitor_read_unavailable: no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.callGateway(ctx, gatewayMonitorReadMethod, gatewayReverseMonitorReadParams{
		SearchToken:        binding.searchToken,
		monitorReadRequest: req.monitorReadRequest,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalMonitorReadBroker(ctx context.Context, boundSessionID string, req monitorReadRequest) (json.RawMessage, error) {
	sockPath := inventorySearchSocketPath()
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
		monitorReadRequest: req,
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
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

func handleMonitorReadMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req monitorReadRequest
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

func handleGatewayMonitorReadReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayReverseMonitorReadParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32602, Message: "invalid monitor_read params"}})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32001, Message: "monitor_read_unauthorized"}})
		return
	}
	if h.monitorStore == nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32002, Message: "monitor_store_unavailable"}})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	result, rpcErr := executeGatewayMonitorRead(ctx, h, auth, params.monitorReadRequest)
	if rpcErr != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: rpcErr})
		return
	}
	_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func executeGatewayMonitorRead(ctx context.Context, h *GatewayHub, auth TokenAuth, req monitorReadRequest) (any, *api.RPCError) {
	limit := req.Limit
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}
	switch strings.ToLower(strings.TrimSpace(req.Operation)) {
	case "runs":
		cluster := strings.TrimSpace(req.Cluster)
		instance := strings.TrimSpace(req.Instance)
		if (cluster != "") != (instance != "") || (cluster != "" && (!monitorID(cluster) || !monitorID(instance))) {
			return nil, &api.RPCError{Code: -32602, Message: "cluster and instance must both be valid when filtering runs"}
		}
		if cluster != "" && !h.monitorStore.UserIsPlatformAdmin(auth.UserID) && !h.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance) {
			return nil, &api.RPCError{Code: -32003, Message: "monitor_target_forbidden"}
		}
		skill := strings.ToLower(strings.TrimSpace(req.Skill))
		if skill != "" && !skillSlugPattern.MatchString(skill) {
			return nil, &api.RPCError{Code: -32602, Message: "invalid skill slug"}
		}
		runs, err := h.monitorStore.ListMonitorRunsFiltered(ctx, auth, monitorRunListFilter{
			ScheduleID: strings.TrimSpace(req.ScheduleID),
			Skill:      skill,
			Status:     strings.TrimSpace(req.Status),
			Cluster:    cluster,
			Instance:   instance,
			Limit:      limit,
		})
		if err != nil {
			return nil, &api.RPCError{Code: -32000, Message: "monitor_runs_unavailable"}
		}
		for i := range runs {
			runs[i].Summary = redactSecretText(runs[i].Summary)
		}
		return map[string]any{"runs": runs, "returned": len(runs)}, nil

	case "run_detail":
		runID := strings.TrimSpace(req.RunID)
		if runID == "" {
			return nil, &api.RPCError{Code: -32602, Message: "run_detail requires run_id"}
		}
		run, items, err := h.monitorStore.GetMonitorRunDetail(ctx, auth, runID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &api.RPCError{Code: -32004, Message: "monitor_run_not_found"}
			}
			return nil, &api.RPCError{Code: -32000, Message: "monitor_run_unavailable"}
		}
		run.Summary = redactSecretText(run.Summary)
		q := strings.ToLower(strings.TrimSpace(req.Query))
		statusFilter := strings.ToLower(strings.TrimSpace(req.Status))
		matched := make([]map[string]any, 0, min(limit, len(items)))
		totalMatched := 0
		for _, it := range items {
			if statusFilter != "" && strings.ToLower(it.Status) != statusFilter {
				continue
			}
			if q != "" && !monitorItemMatchesQuery(it, q) {
				continue
			}
			totalMatched++
			if len(matched) >= limit {
				continue
			}
			checks := make([]map[string]any, 0, len(it.Checks))
			for _, ck := range it.Checks {
				checks = append(checks, map[string]any{
					"id":       ck.ID,
					"name":     ck.Name,
					"category": ck.Category,
					"status":   ck.Status,
					"value":    redactSecretText(ck.Value),
					"detail":   redactSecretText(ck.Detail),
				})
			}
			row := map[string]any{
				"asset_id":       it.AssetID,
				"asset_name":     it.AssetName,
				"asset_kind":     it.AssetKind,
				"cluster":        it.Cluster,
				"instance":       it.Instance,
				"strategy":       it.Strategy,
				"status":         it.Status,
				"reason":         redactSecretText(it.Reason),
				"started_at_ms":  it.StartedAtMs,
				"finished_at_ms": it.FinishedAtMs,
				"checks":         checks,
			}
			if req.IncludeMarkdown && strings.TrimSpace(it.ArtifactMarkdown) != "" {
				md := redactSecretText(it.ArtifactMarkdown)
				if len(md) > 4096 {
					md = md[:4096] + "\n...(truncated)"
				}
				row["artifact_markdown"] = md
			}
			matched = append(matched, row)
		}
		return map[string]any{
			"run":           run,
			"total_items":   len(items),
			"total_matched": totalMatched,
			"returned":      len(matched),
			"truncated":     totalMatched > len(matched),
			"items":         matched,
		}, nil

	case "overview":
		rng := strings.TrimSpace(req.Range)
		if rng == "" {
			rng = "24h"
		}
		cluster := strings.TrimSpace(req.Cluster)
		if cluster != "" && !monitorID(cluster) {
			return nil, &api.RPCError{Code: -32602, Message: "invalid cluster"}
		}
		resp, err := h.BuildMonitorOverview(ctx, auth, rng, cluster, strings.TrimSpace(req.Kind), strings.TrimSpace(req.Tag))
		if err != nil {
			return nil, &api.RPCError{Code: -32000, Message: redactSecretText(err.Error())}
		}
		return resp, nil

	default:
		return nil, &api.RPCError{Code: -32602, Message: "unsupported monitor_read operation: use runs, run_detail, or overview"}
	}
}

func monitorItemMatchesQuery(it monitorRunItemRecord, qLower string) bool {
	if strings.Contains(strings.ToLower(it.AssetID), qLower) ||
		strings.Contains(strings.ToLower(it.AssetName), qLower) ||
		strings.Contains(strings.ToLower(it.Cluster), qLower) ||
		strings.Contains(strings.ToLower(it.Instance), qLower) ||
		strings.Contains(strings.ToLower(it.Strategy), qLower) ||
		strings.Contains(strings.ToLower(it.Reason), qLower) {
		return true
	}
	for _, ck := range it.Checks {
		if strings.Contains(strings.ToLower(ck.ID), qLower) ||
			strings.Contains(strings.ToLower(ck.Name), qLower) ||
			strings.Contains(strings.ToLower(ck.Detail), qLower) {
			return true
		}
	}
	return false
}
