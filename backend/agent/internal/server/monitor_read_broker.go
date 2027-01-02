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
	"sort"
	"strings"
	"time"

	"github.com/user/doops/protocol/api"
)

const (
	monitorReadMCPToolName   = "monitor_read"
	gatewayMonitorReadMethod = "gateway/monitor/read"
)

var monitorReadOperations = []string{"runs", "run_detail", "overview"}

type monitorReadRequest struct {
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
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	switch strings.ToLower(strings.TrimSpace(req.Operation)) {
	case "runs":
		cluster := strings.TrimSpace(req.Cluster)
		instance := strings.TrimSpace(req.Instance)
		if (cluster != "") != (instance != "") || (cluster != "" && (!monitorID(cluster) || !monitorID(instance))) {
			return nil, &api.RPCError{Code: -32602, Message: "cluster and instance must both be valid when filtering runs"}
		}
		isAdmin := h.monitorStore.UserIsPlatformAdmin(auth.UserID)
		if cluster != "" && !isAdmin && !h.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance) {
			return nil, &api.RPCError{Code: -32003, Message: "monitor_target_forbidden"}
		}
		skill := strings.ToLower(strings.TrimSpace(req.Skill))
		if skill != "" && !skillSlugPattern.MatchString(skill) {
			return nil, &api.RPCError{Code: -32602, Message: "invalid skill slug"}
		}
		var adminSkills map[string]bool
		if !isAdmin {
			adminSkills = adminOnlySystemSkillSlugs(ctx, h.skillsStore, h.monitorStore)
			if skill != "" && adminSkills[skill] {
				return nil, &api.RPCError{Code: -32003, Message: capabilityAdminRequiredCode}
			}
		}
		fetchLimit := offset + limit + 1
		if !isAdmin && len(adminSkills) > 0 && fetchLimit < 250 {
			fetchLimit = min(500, fetchLimit*2)
		}
		if fetchLimit > 500 {
			fetchLimit = 500
		}
		var before *monitorRunRecord
		if req.BeforeStartedMs > 0 {
			before = &monitorRunRecord{StartedAtMs: req.BeforeStartedMs, ID: strings.TrimSpace(req.BeforeID)}
		}
		allRuns, err := h.monitorStore.ListMonitorRunsFiltered(ctx, auth, monitorRunListFilter{
			Before:     before,
			ScheduleID: strings.TrimSpace(req.ScheduleID),
			Skill:      skill,
			Status:     strings.TrimSpace(req.Status),
			Cluster:    cluster,
			Instance:   instance,
			Limit:      fetchLimit,
		})
		if err != nil {
			return nil, &api.RPCError{Code: -32000, Message: "monitor_runs_unavailable"}
		}
		if !isAdmin && len(adminSkills) > 0 {
			allRuns = filterVisibleMonitorRunsForAccess(false, allRuns, adminSkills)
		}
		hasMore := false
		runs := allRuns
		if offset >= len(runs) {
			runs = []monitorRunRecord{}
		} else {
			runs = runs[offset:]
			if len(runs) > limit {
				runs = runs[:limit]
				hasMore = true
			}
		}
		compactMonitorRunRecords(runs)
		resp := map[string]any{
			"runs":      runs,
			"offset":    offset,
			"returned":  len(runs),
			"truncated": hasMore,
		}
		if hasMore && len(runs) > 0 {
			last := runs[len(runs)-1]
			resp["next_offset"] = offset + len(runs)
			resp["next_before_ms"] = last.StartedAtMs
			resp["next_before_id"] = last.ID
		}
		return resp, nil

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
		if !h.monitorStore.UserIsPlatformAdmin(auth.UserID) {
			adminSkills := adminOnlySystemSkillSlugs(ctx, h.skillsStore, h.monitorStore)
			if monitorRunRequiresPlatformAdmin(run, items, adminSkills) {
				return nil, &api.RPCError{Code: -32003, Message: capabilityAdminRequiredCode}
			}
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
			if totalMatched <= offset || len(matched) >= limit {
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
				if len(md) > 16384 {
					md = truncateUTF8Head(md, 16384) + "\n...(truncated)"
				}
				row["artifact_markdown"] = md
			}
			matched = append(matched, row)
		}
		hasMore := offset+len(matched) < totalMatched
		resp := map[string]any{
			"run":           run,
			"total_items":   len(items),
			"total_matched": totalMatched,
			"offset":        offset,
			"returned":      len(matched),
			"truncated":     hasMore,
			"items":         matched,
		}
		if hasMore {
			resp["next_offset"] = offset + len(matched)
		}
		return resp, nil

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
		return buildCompactMonitorOverview(resp, req, limit), nil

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

func buildCompactMonitorOverview(resp monitorOverviewResponse, req monitorReadRequest, limit int) map[string]any {
	rawStatusCounts := map[string]int{}
	var onlineHealthy, onlineWarning, onlineCritical, offlineAssets int
	var offlineRawCritical, offlineRawWarning, staleAssets int
	attention := make([]monitorResourceSnapshot, 0)
	for _, r := range resp.Resources {
		st := strings.ToLower(strings.TrimSpace(r.Status))
		if st == "" {
			st = "unknown"
		}
		rawStatusCounts[st]++
		if r.Stale {
			staleAssets++
		}
		switch {
		case !r.Online || st == "offline":
			offlineAssets++
			if st == "critical" || st == "error" {
				offlineRawCritical++
			} else if st == "warning" {
				offlineRawWarning++
			}
		case st == "critical" || st == "error":
			onlineCritical++
			attention = append(attention, r)
		case st == "warning":
			onlineWarning++
			attention = append(attention, r)
		default:
			onlineHealthy++
		}
	}

	recentRuns := make([]monitorRunRecord, len(resp.RecentRuns))
	copy(recentRuns, resp.RecentRuns)
	compactMonitorRunRecords(recentRuns)

	topCPU := resp.TopCPU
	if len(topCPU) > 5 {
		topCPU = topCPU[:5]
	}
	topMem := resp.TopMemory
	if len(topMem) > 5 {
		topMem = topMem[:5]
	}
	topDisk := resp.TopDisk
	if len(topDisk) > 5 {
		topDisk = topDisk[:5]
	}

	out := map[string]any{
		"scope":   resp.Scope,
		"range":   resp.Range,
		"from_ms": resp.FromMs,
		"to_ms":   resp.ToMs,
		"summary": resp.Summary,
		"by_kind": resp.ByKind,
		"status_breakdown": map[string]any{
			"online_healthy":                   onlineHealthy,
			"online_warning":                   onlineWarning,
			"online_critical":                  onlineCritical,
			"offline_assets":                   offlineAssets,
			"offline_with_raw_critical_status": offlineRawCritical,
			"offline_with_raw_warning_status":  offlineRawWarning,
			"stale_assets":                     staleAssets,
			"raw_status_counts":                rawStatusCounts,
			"note":                             "summary.critical_assets counts online critical/error assets only; assets with !online or status=='offline' are classified under summary.offline_assets even if their last raw snapshot status is critical/error.",
		},
		"top_cpu":          compactMonitorSnapshots(topCPU),
		"top_memory":       compactMonitorSnapshots(topMem),
		"top_disk":         compactMonitorSnapshots(topDisk),
		"trends":           resp.Trends,
		"threshold_alerts": resp.ThresholdAlerts,
		"recent_runs":      recentRuns,
		"resources_total":  len(resp.Resources),
	}

	qLower := strings.ToLower(strings.TrimSpace(req.Query))
	statusFilter := strings.ToLower(strings.TrimSpace(req.Status))
	if req.IncludeResources || qLower != "" || statusFilter != "" {
		matched := make([]monitorResourceSnapshot, 0)
		for _, r := range resp.Resources {
			if statusFilter != "" && !monitorSnapshotMatchesStatus(r, statusFilter) {
				continue
			}
			if qLower != "" && !monitorSnapshotMatchesQuery(r, qLower) {
				continue
			}
			matched = append(matched, r)
		}
		offset := req.Offset
		if offset < 0 {
			offset = 0
		}
		end := offset + limit
		var page []monitorResourceSnapshot
		if offset < len(matched) {
			if end > len(matched) {
				end = len(matched)
			}
			page = matched[offset:end]
		}
		out["resources_matched"] = len(matched)
		out["resources_offset"] = offset
		out["resources_returned"] = len(page)
		out["resources_truncated"] = offset+len(page) < len(matched)
		out["resources"] = compactMonitorSnapshots(page)
		return out
	}

	sort.Slice(attention, func(i, j int) bool {
		ri := monitorCheckStatusRank(strings.ToLower(attention[i].Status))
		rj := monitorCheckStatusRank(strings.ToLower(attention[j].Status))
		if ri != rj {
			return ri > rj
		}
		return attention[i].CollectedAtMs > attention[j].CollectedAtMs
	})
	attnLimit := min(limit, 8)
	if len(attention) > attnLimit {
		out["attention_sample_truncated"] = true
		attention = attention[:attnLimit]
	} else {
		out["attention_sample_truncated"] = false
	}
	out["attention_sample"] = compactMonitorSnapshots(attention)
	return out
}

func compactMonitorRunRecords(runs []monitorRunRecord) {
	for i := range runs {
		runs[i].Summary = truncateUTF8Head(redactSecretText(runs[i].Summary), 512)
		runs[i].Prompt = truncateUTF8Head(redactSecretText(runs[i].Prompt), 256)
		runs[i].Command = truncateUTF8Head(redactSecretText(runs[i].Command), 256)
		if runs[i].AIAnalysis != nil {
			copied := *runs[i].AIAnalysis
			copied.Verdict = truncateUTF8Head(redactSecretText(copied.Verdict), 240)
			copied.Summary = ""
			runs[i].AIAnalysis = &copied
		}
	}
}

func compactMonitorSnapshots(in []monitorResourceSnapshot) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, r := range in {
		row := map[string]any{
			"cluster":         r.Cluster,
			"instance":        r.Instance,
			"asset_id":        r.AssetID,
			"asset_name":      r.AssetName,
			"asset_kind":      r.AssetKind,
			"strategy":        r.Strategy,
			"status":          r.Status,
			"online":          r.Online,
			"stale":           r.Stale,
			"collected_at_ms": r.CollectedAtMs,
		}
		if r.CollectorMethod != "" {
			row["collector_method"] = r.CollectorMethod
		}
		if r.RunID != "" {
			row["run_id"] = r.RunID
		}
		if r.CPUPercent != nil {
			row["cpu_percent"] = *r.CPUPercent
		}
		if r.MemoryPercent != nil {
			row["memory_percent"] = *r.MemoryPercent
		}
		if r.DiskPercent != nil {
			row["disk_percent"] = *r.DiskPercent
		}
		if len(r.Tags) > 0 {
			row["tags"] = r.Tags
		}
		if r.IssueSummary != "" {
			row["issue_summary"] = redactSecretText(r.IssueSummary)
		}
		if len(r.Issues) > 0 {
			issues := make([]map[string]any, 0, min(len(r.Issues), 3))
			for _, iss := range r.Issues {
				if len(issues) >= 3 {
					break
				}
				issues = append(issues, map[string]any{
					"id":       iss.ID,
					"name":     iss.Name,
					"category": iss.Category,
					"status":   iss.Status,
					"value":    truncateUTF8Head(redactSecretText(iss.Value), 64),
					"detail":   truncateUTF8Head(redactSecretText(iss.Detail), 120),
				})
			}
			row["issues"] = issues
		}
		out = append(out, row)
	}
	return out
}

func monitorSnapshotMatchesStatus(r monitorResourceSnapshot, statusFilter string) bool {
	st := strings.ToLower(strings.TrimSpace(r.Status))
	switch statusFilter {
	case "offline":
		return !r.Online || st == "offline"
	case "online_critical":
		return r.Online && (st == "critical" || st == "error")
	case "online_warning":
		return r.Online && st == "warning"
	default:
		return st == statusFilter
	}
}

func monitorSnapshotMatchesQuery(r monitorResourceSnapshot, qLower string) bool {
	if strings.Contains(strings.ToLower(r.AssetID), qLower) ||
		strings.Contains(strings.ToLower(r.AssetName), qLower) ||
		strings.Contains(strings.ToLower(r.Cluster), qLower) ||
		strings.Contains(strings.ToLower(r.Instance), qLower) ||
		strings.Contains(strings.ToLower(r.Strategy), qLower) ||
		strings.Contains(strings.ToLower(r.IssueSummary), qLower) {
		return true
	}
	for _, tag := range r.Tags {
		if strings.Contains(strings.ToLower(tag), qLower) {
			return true
		}
	}
	for _, iss := range r.Issues {
		if strings.Contains(strings.ToLower(iss.ID), qLower) ||
			strings.Contains(strings.ToLower(iss.Name), qLower) ||
			strings.Contains(strings.ToLower(iss.Detail), qLower) {
			return true
		}
	}
	return false
}
