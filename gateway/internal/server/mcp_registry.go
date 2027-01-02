package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

type platformMCPServerRecord struct {
	Slug            string                    `json:"slug"`
	Name            string                    `json:"name"`
	Description     string                    `json:"description"`
	Scope           string                    `json:"scope"`     // system | custom
	Transport       string                    `json:"transport"` // stdio | http | sse
	Command         string                    `json:"command,omitempty"`
	Args            []string                  `json:"args,omitempty"`
	URL             string                    `json:"url,omitempty"`
	Env             map[string]string         `json:"-"`
	Headers         map[string]string         `json:"-"`
	EnvKeys         []string                  `json:"env_keys,omitempty"`
	HeaderKeys      []string                  `json:"header_keys,omitempty"`
	Enabled         bool                      `json:"enabled"`
	AutoStart       bool                      `json:"auto_start"`
	ToolTimeoutSecs int                       `json:"tool_timeout_secs"`
	TargetModes     []string                  `json:"target_modes,omitempty"`
	ReadTools       []string                  `json:"read_tools,omitempty"`
	ApplyTools      []string                  `json:"apply_tools,omitempty"`
	LastProbeStatus string                    `json:"last_probe_status,omitempty"`
	LastProbeError  string                    `json:"last_probe_error,omitempty"`
	LastProbeAtMs   int64                     `json:"last_probe_at_ms,omitempty"`
	LastLatencyMs   int64                     `json:"last_latency_ms,omitempty"`
	Tools           []agentserver.McpToolMeta `json:"tools"`
	OwnerID         string                    `json:"owner_id"`
	OwnerName       string                    `json:"owner_name"`
	CreatedAtMs     int64                     `json:"created_at_ms"`
	UpdatedAtMs     int64                     `json:"updated_at_ms"`
	CanEdit         bool                      `json:"can_edit"`
	CanDelete       bool                      `json:"can_delete"`
}

func mcpSortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mcpSecretAAD(slug, field string) []byte {
	return []byte("doops/platform-mcp/v2\x00" + slug + "\x00" + field)
}

var builtinSystemMCPServers = []platformMCPServerRecord{
	{
		Slug:            "doops",
		Name:            "DoOps 内置运维 MCP",
		Description:     "Agent 原生内置 MCP Server（stdio），提供 Kubernetes 只读诊断、Helm 发布、Nginx 网站运维与目标知识库读写工具。",
		Scope:           "system",
		Transport:       "stdio",
		Command:         "/app/doops-agent",
		Args:            []string{"mcp-stdio", "--domain", "doops"},
		Enabled:         true,
		AutoStart:       true,
		ToolTimeoutSecs: agentserver.McpToolTimeoutSeconds(),
		OwnerID:         "system",
		OwnerName:       "system",
	},
}

// The caller skipped the insert when the slug already exists, so slug
// (the table's primary key) is the only conflict INSERT OR IGNORE had
// to absorb; an existing row must stay exactly as stored.

func (r platformMCPServerRecord) toAgentEntry() agentserver.AgentMCPServerEntry {
	probed := make([]string, 0, len(r.Tools))
	for _, t := range r.Tools {
		if t.Name != "" {
			probed = append(probed, t.Name)
		}
	}
	return agentserver.AgentMCPServerEntry{
		Name:            r.Slug,
		Transport:       r.Transport,
		Command:         r.Command,
		Args:            r.Args,
		URL:             r.URL,
		Env:             r.Env,
		Headers:         r.Headers,
		AutoStart:       r.AutoStart,
		ToolTimeoutSecs: r.ToolTimeoutSecs,
		TargetModes:     append([]string(nil), r.TargetModes...),
		ReadTools:       append([]string(nil), r.ReadTools...),
		ApplyTools:      append([]string(nil), r.ApplyTools...),
		ProbedTools:     probed,
	}
}

type mcpMutationRequest struct {
	Action          string             `json:"action"` // upsert | toggle | delete | sync | probe
	Slug            string             `json:"slug,omitempty"`
	Name            string             `json:"name,omitempty"`
	Description     string             `json:"description,omitempty"`
	Transport       string             `json:"transport,omitempty"`
	Command         string             `json:"command,omitempty"`
	Args            []string           `json:"args,omitempty"`
	URL             string             `json:"url,omitempty"`
	Env             map[string]string  `json:"env,omitempty"`
	Headers         map[string]string  `json:"headers,omitempty"`
	TargetModes     []string           `json:"target_modes,omitempty"`
	ReadTools       []string           `json:"read_tools,omitempty"`
	ApplyTools      []string           `json:"apply_tools,omitempty"`
	Enabled         *bool              `json:"enabled,omitempty"`
	AutoStart       *bool              `json:"auto_start,omitempty"`
	ToolTimeoutSecs int                `json:"tool_timeout_secs,omitempty"`
	Targets         []monitorTargetRef `json:"targets,omitempty"`
	Target          *monitorTargetRef  `json:"target,omitempty"`
}

func writeMCPHTTPError(w http.ResponseWriter, status int, code, msg string) {
	agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{Error: code, Code: code, Message: msg})
}

func (h *GatewayHub) HandlePlatformMCPServers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	subPath := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/mcp-servers"), "/")

	switch r.Method {
	case http.MethodGet:
		if subPath != "" {
			if !agentserver.McpSlugPattern.MatchString(subPath) {
				writeMCPHTTPError(w, 400, "invalid_mcp_slug", "MCP 标识仅支持小写字母、数字、下划线和连字符")
				return
			}
			rec, err := h.skillsStore.GetPlatformMCPServer(r.Context(), auth, subPath)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					writeMCPHTTPError(w, 404, "mcp_not_found", "MCP Server 不存在或无权查看")
					return
				}
				writeMCPHTTPError(w, 503, "mcp_store_unavailable", "无法读取 MCP Server 详情")
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"server": rec})
			return
		}
		servers, err := h.skillsStore.ListPlatformMCPServers(r.Context(), auth)
		if err != nil {
			writeMCPHTTPError(w, 503, "mcp_store_unavailable", "无法读取 MCP Server 列表")
			return
		}
		resp := map[string]any{"servers": servers}
		if rawTarget := strings.TrimSpace(r.URL.Query().Get("target")); rawTarget != "" {
			cluster, instance, ok := strings.Cut(rawTarget, "/")
			if !ok || !monitorID(cluster) || !monitorID(instance) {
				writeMCPHTTPError(w, 400, "invalid_target", "目标格式应为 cluster/instance")
				return
			}
			isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
			if !isAdmin && !h.skillsStore.UserCanUseTarget(auth.UserID, cluster, instance) {
				writeMCPHTTPError(w, 403, "target_forbidden", "当前账号无权访问该目标")
				return
			}
			probe := r.URL.Query().Get("probe") == "1" || r.URL.Query().Get("probe") == "true"
			live, liveErr := h.inspectAgentMCPServers(r.Context(), auth, monitorTargetRef{Cluster: cluster, Instance: instance}, "", probe, nil)
			if liveErr != nil {
				resp["agent_error"] = agentserver.TrimTail(agentserver.SanitizeSecretText(liveErr.Error()), 240)
			} else {
				resp["agent_servers"] = live
				if probe && isAdmin {
					for _, item := range live {
						h.skillsStore.SavePlatformMCPProbeResult(r.Context(), item)
					}
					if refreshed, err := h.skillsStore.ListPlatformMCPServers(r.Context(), auth); err == nil {
						resp["servers"] = refreshed
					}
				}
			}
		}
		agentserver.WriteJSONHTTP(w, resp)

	case http.MethodPost:
		if subPath != "" {
			writeMCPHTTPError(w, 405, "method_not_allowed", "不支持对该路径 POST")
			return
		}
		var req mcpMutationRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			writeMCPHTTPError(w, 400, "invalid_mcp_json", "MCP 请求格式无效")
			return
		}
		res, code, msg, status := h.applyPlatformMCPMutation(r.Context(), auth, req)
		if status != http.StatusOK {
			writeMCPHTTPError(w, status, code, msg)
			return
		}
		agentserver.WriteJSONHTTP(w, res)

	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *GatewayHub) applyPlatformMCPMutation(ctx context.Context, auth TokenAuth, req mcpMutationRequest) (any, string, string, int) {
	isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
	slug := strings.ToLower(strings.TrimSpace(req.Slug))
	auditID, startErr := h.skillsStore.StartAudit(AuditEvent{
		Action:         GatewayAction("mcp:" + req.Action),
		Session:        "mcp-registry",
		CommandSummary: fmt.Sprintf("action=%s slug=%s", req.Action, slug),
	}.withAuth(auth))
	if startErr != nil {
		return nil, "audit_unavailable", "审计服务不可用，已拒绝 MCP Server 变更", http.StatusServiceUnavailable
	}
	finish := func(errCode string) {
		if auditID <= 0 {
			return
		}
		var err error
		if errCode == "" {
			err = h.skillsStore.FinishAudit(auditID, AuditFinish{Status: "success"})
		} else {
			err = h.skillsStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: errCode})
		}
		if err != nil {
			log.Printf("[gateway] mcp audit finish failed: id=%d action=%s err=%v", auditID, req.Action, err)
		}
	}

	switch req.Action {
	case "upsert":
		if !isAdmin {
			finish("mcp_admin_required")
			return nil, "mcp_admin_required", "仅平台管理员可创建或修改自定义 MCP Server", 403
		}
		if !agentserver.McpSlugPattern.MatchString(slug) {
			finish("invalid_mcp_slug")
			return nil, "invalid_mcp_slug", "MCP 标识须为小写字母、数字、下划线或连字符（1–48 位）", 400
		}
		if slug == "doops" {
			finish("builtin_mcp_immutable")
			return nil, "builtin_mcp_immutable", "内置系统 MCP（doops）由 Agent 镜像托管，不可覆盖", 409
		}
		existing, existErr := h.skillsStore.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, slug)
		if existErr == nil {
			if existing.Scope == "system" {
				finish("builtin_mcp_immutable")
				return nil, "builtin_mcp_immutable", "内置系统 MCP 不可修改", 409
			}
		} else if !errors.Is(existErr, sql.ErrNoRows) {
			finish("mcp_store_unavailable")
			return nil, "mcp_store_unavailable", "读取既有 MCP Server 配置失败", 503
		}
		envMap := req.Env
		headersMap := req.Headers
		transportNorm := strings.ToLower(strings.TrimSpace(req.Transport))
		if existErr == nil {
			if transportNorm == "stdio" && envMap == nil {
				envMap = existing.Env
			}
			if transportNorm != "stdio" && headersMap == nil {
				headersMap = existing.Headers
			}
			if req.ReadTools == nil {
				req.ReadTools = existing.ReadTools
			}
			if req.ApplyTools == nil {
				req.ApplyTools = existing.ApplyTools
			}
			if req.TargetModes == nil {
				req.TargetModes = existing.TargetModes
			}
		}
		if transportNorm == "stdio" {
			headersMap = nil
		} else {
			envMap = nil
		}
		entry := agentserver.AgentMCPServerEntry{
			Name:            slug,
			Transport:       req.Transport,
			Command:         req.Command,
			Args:            req.Args,
			URL:             req.URL,
			Env:             envMap,
			Headers:         headersMap,
			AutoStart:       req.AutoStart == nil || *req.AutoStart,
			ToolTimeoutSecs: req.ToolTimeoutSecs,
			TargetModes:     req.TargetModes,
			ReadTools:       req.ReadTools,
			ApplyTools:      req.ApplyTools,
		}
		if err := agentserver.ValidateMCPServerEntry(&entry); err != nil {
			finish("invalid_mcp_config")
			return nil, "invalid_mcp_config", err.Error(), 400
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = slug
		}
		if len(name) > 128 {
			name = agentserver.TruncateUTF8Head(name, 128)
		}
		desc := strings.TrimSpace(req.Description)
		if len(desc) > 512 {
			desc = agentserver.TruncateUTF8Head(desc, 512)
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		ownerID := auth.UserID
		ownerName := auth.UserID
		if dbUserName, ok := h.skillsStore.LookupUserNameByID(ctx, auth.UserID); ok {
			ownerName = dbUserName
		}
		if existErr == nil && existing.OwnerID != "" {
			ownerID = existing.OwnerID
			ownerName = existing.OwnerName
		}
		rec := platformMCPServerRecord{
			Slug:            slug,
			Name:            name,
			Description:     desc,
			Scope:           "custom",
			Transport:       entry.Transport,
			Command:         entry.Command,
			Args:            entry.Args,
			URL:             entry.URL,
			Env:             entry.Env,
			Headers:         entry.Headers,
			Enabled:         enabled,
			AutoStart:       entry.AutoStart,
			ToolTimeoutSecs: entry.ToolTimeoutSecs,
			TargetModes:     entry.TargetModes,
			ReadTools:       entry.ReadTools,
			ApplyTools:      entry.ApplyTools,
			OwnerID:         ownerID,
			OwnerName:       ownerName,
		}
		if _, err := h.skillsStore.UpsertPlatformMCPServer(ctx, rec); err != nil {
			if errors.Is(err, ErrSecretKeyUnavailable) {
				finish("mcp_secret_key_unavailable")
				return nil, "mcp_secret_key_unavailable", "保存 MCP 敏感环境变量或请求头前需配置 DOOPS_GATEWAY_SECRET_KEY", 503
			}
			finish("mcp_save_failed")
			return nil, "mcp_save_failed", "保存 MCP Server 配置失败", 503
		}
		saved, _ := h.skillsStore.GetPlatformMCPServer(ctx, auth, slug)
		finish("")
		return map[string]any{"server": saved}, "", "", 200

	case "toggle":
		if !isAdmin {
			finish("mcp_admin_required")
			return nil, "mcp_admin_required", "仅平台管理员可启停自定义 MCP Server", 403
		}
		if !agentserver.McpSlugPattern.MatchString(slug) || req.Enabled == nil {
			finish("invalid_mcp_toggle")
			return nil, "invalid_mcp_toggle", "缺少 MCP 标识或启用状态", 400
		}
		existing, err := h.skillsStore.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, slug)
		if err != nil {
			finish("mcp_not_found")
			return nil, "mcp_not_found", "MCP Server 不存在", 404
		}
		if existing.Scope == "system" {
			finish("builtin_mcp_immutable")
			return nil, "builtin_mcp_immutable", "内置系统 MCP 不可停用", 409
		}
		if err := h.skillsStore.TogglePlatformMCPServer(ctx, slug, *req.Enabled); err != nil {
			finish("mcp_toggle_failed")
			return nil, "mcp_toggle_failed", "切换 MCP 状态失败", 503
		}
		updated, _ := h.skillsStore.GetPlatformMCPServer(ctx, auth, slug)
		finish("")
		return map[string]any{"server": updated}, "", "", 200

	case "delete":
		if !isAdmin {
			finish("mcp_admin_required")
			return nil, "mcp_admin_required", "仅平台管理员可删除自定义 MCP Server", 403
		}
		if !agentserver.McpSlugPattern.MatchString(slug) {
			finish("invalid_mcp_slug")
			return nil, "invalid_mcp_slug", "缺少 MCP 标识", 400
		}
		existing, err := h.skillsStore.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, slug)
		if err != nil {
			finish("mcp_not_found")
			return nil, "mcp_not_found", "MCP Server 不存在", 404
		}
		if existing.Scope == "system" {
			finish("builtin_mcp_immutable")
			return nil, "builtin_mcp_immutable", "内置系统 MCP 不可删除", 409
		}
		if err := h.skillsStore.DeletePlatformMCPServer(ctx, slug); err != nil {
			finish("mcp_delete_failed")
			return nil, "mcp_delete_failed", "删除 MCP Server 失败", 503
		}
		finish("")
		return map[string]any{"deleted": slug}, "", "", 200

	case "sync":
		if !isAdmin {
			finish("mcp_admin_required")
			return nil, "mcp_admin_required", "仅平台管理员可向 Agent 同步自定义 MCP Server", 403
		}
		results, syncErr := h.syncMCPServersToTargets(ctx, auth, req.Targets)
		if syncErr != nil {
			finish("mcp_sync_failed")
			return nil, "mcp_sync_failed", syncErr.Error(), 400
		}
		finish("")
		return map[string]any{"results": results}, "", "", 200

	case "probe":
		var target monitorTargetRef
		if req.Target != nil && monitorID(req.Target.Cluster) && monitorID(req.Target.Instance) {
			target = *req.Target
		} else {
			online := h.ListTargets()
			for _, t := range online {
				if isAdmin || h.skillsStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
					target = monitorTargetRef{Cluster: t.Cluster, Instance: t.Instance}
					break
				}
			}
		}
		if target.Cluster == "" || target.Instance == "" {
			finish("no_online_target")
			return nil, "no_online_target", "当前没有可用于探测的在线 Agent 目标", 400
		}
		if !isAdmin && !h.skillsStore.UserCanUseTarget(auth.UserID, target.Cluster, target.Instance) {
			finish("target_forbidden")
			return nil, "target_forbidden", "当前账号无权探测该目标", 403
		}
		var adHoc *agentserver.AgentMCPServerEntry
		probeName := slug
		if slug != "" {
			rec, err := h.skillsStore.GetPlatformMCPServer(ctx, auth, slug)
			if err != nil {
				if !isAdmin && errors.Is(err, sql.ErrNoRows) {
					finish("mcp_admin_required")
					return nil, "mcp_admin_required", "仅平台管理员可探测自定义 MCP Server", 403
				}
				finish("mcp_not_found")
				return nil, "mcp_not_found", "待探测的 MCP Server 不存在", 404
			}
			if rec.Scope == "custom" {
				if !isAdmin {
					finish("mcp_admin_required")
					return nil, "mcp_admin_required", "仅平台管理员可探测自定义 MCP Server", 403
				}
				e := rec.toAgentEntry()
				adHoc = &e
				probeName = ""
			}
		}
		live, probeErr := h.inspectAgentMCPServers(ctx, auth, target, probeName, true, adHoc)
		if probeErr != nil {
			finish("mcp_probe_failed")
			return nil, "mcp_probe_failed", "目标 MCP 探测失败：" + agentserver.TrimTail(agentserver.SanitizeSecretText(probeErr.Error()), 200), 503
		}
		if isAdmin {
			for _, item := range live {
				h.skillsStore.SavePlatformMCPProbeResult(ctx, item)
			}
		}
		servers, _ := h.skillsStore.ListPlatformMCPServers(ctx, auth)
		finish("")
		return map[string]any{
			"target":        target,
			"probe_results": live,
			"servers":       servers,
		}, "", "", 200

	default:
		finish("invalid_mcp_action")
		return nil, "invalid_mcp_action", "不支持的操作类型", 400
	}
}

type mcpSyncTargetResult struct {
	Cluster      string                               `json:"cluster"`
	Instance     string                               `json:"instance"`
	Status       string                               `json:"status"` // ok | error | offline
	SyncedCount  int                                  `json:"synced_count"`
	TotalServers int                                  `json:"total_servers"`
	ProbeResults []agentserver.McpInspectServerResult `json:"probe_results,omitempty"`
	Error        string                               `json:"error,omitempty"`
}

func (h *GatewayHub) syncMCPServersToTargets(ctx context.Context, auth TokenAuth, requested []monitorTargetRef) ([]mcpSyncTargetResult, error) {
	isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
	allServers, err := h.skillsStore.ListPlatformMCPServers(ctx, TokenAuth{UserID: "system"})
	if err != nil {
		return nil, err
	}
	customEntries := make([]agentserver.AgentMCPServerEntry, 0)
	for _, s := range allServers {
		if s.Scope == "custom" && s.Enabled {
			customEntries = append(customEntries, s.toAgentEntry())
		}
	}

	targets := make([]monitorTargetRef, 0)
	if len(requested) > 0 {
		for _, t := range requested {
			if !monitorID(t.Cluster) || !monitorID(t.Instance) {
				return nil, fmt.Errorf("invalid target %s/%s", t.Cluster, t.Instance)
			}
			if !isAdmin && !h.skillsStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
				return nil, fmt.Errorf("forbidden target %s/%s", t.Cluster, t.Instance)
			}
			targets = append(targets, t)
		}
	} else {
		for _, t := range h.ListTargets() {
			if isAdmin || h.skillsStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
				targets = append(targets, monitorTargetRef{Cluster: t.Cluster, Instance: t.Instance})
			}
		}
	}

	results := make([]mcpSyncTargetResult, 0, len(targets))
	for _, tgt := range targets {
		if h.getAgent(tgt.Cluster, tgt.Instance) == nil {
			results = append(results, mcpSyncTargetResult{Cluster: tgt.Cluster, Instance: tgt.Instance, Status: "offline", Error: "target_offline"})
			continue
		}
		callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 45*time.Second)
		rawOut, callErr := h.RunInternalToolCall(callCtx, tgt.Cluster, tgt.Instance, agentserver.McpSyncTool, map[string]any{
			"session_id": "mcp-sync-" + agentserver.RandomHex(4),
			"servers":    customEntries,
			"probe":      len(customEntries) > 0,
		})
		cancel()
		if callErr != nil {
			results = append(results, mcpSyncTargetResult{
				Cluster: tgt.Cluster, Instance: tgt.Instance, Status: "error",
				Error: agentserver.TrimTail(agentserver.SanitizeSecretText(callErr.Error()), 200),
			})
			continue
		}
		var parsed struct {
			SyncedCount  int                                  `json:"synced_count"`
			TotalServers int                                  `json:"total_servers"`
			ProbeResults []agentserver.McpInspectServerResult `json:"probe_results"`
		}
		_ = json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed)
		for _, pr := range parsed.ProbeResults {
			h.skillsStore.SavePlatformMCPProbeResult(ctx, pr)
		}
		results = append(results, mcpSyncTargetResult{
			Cluster:      tgt.Cluster,
			Instance:     tgt.Instance,
			Status:       "ok",
			SyncedCount:  parsed.SyncedCount,
			TotalServers: parsed.TotalServers,
			ProbeResults: parsed.ProbeResults,
		})
	}
	return results, nil
}

func (h *GatewayHub) inspectAgentMCPServers(
	ctx context.Context,
	auth TokenAuth,
	target monitorTargetRef,
	serverName string,
	probe bool,
	adHoc *agentserver.AgentMCPServerEntry,
) ([]agentserver.McpInspectServerResult, error) {
	if h.getAgent(target.Cluster, target.Instance) == nil {
		return nil, fmt.Errorf("target_offline")
	}
	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 30*time.Second)
	defer cancel()
	args := map[string]any{
		"session_id": "mcp-inspect-" + agentserver.RandomHex(4),
		"probe":      probe,
	}
	if serverName != "" {
		args["server_name"] = serverName
	}
	if adHoc != nil {
		args["ad_hoc"] = adHoc
	}
	rawOut, err := h.RunInternalToolCall(callCtx, target.Cluster, target.Instance, agentserver.McpInspectTool, args)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Servers []agentserver.McpInspectServerResult `json:"servers"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed); err != nil {
		return nil, fmt.Errorf("invalid_mcp_inspect_response")
	}
	return parsed.Servers, nil
}
