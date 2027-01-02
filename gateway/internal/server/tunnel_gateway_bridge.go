package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// tunnelGatewayBridge connects DoOps Gateway's target authorization boundary
// to an external/shared tunnel-gateway service (Mode A L4 SNI + Mode B L7
// authenticated HTTP/WS port preview), without duplicating tunnel transport
// or adding Gateway schema tables.
type tunnelGatewayBridge struct {
	hub        *GatewayHub
	httpClient *http.Client
}

func newTunnelGatewayBridge(hub *GatewayHub) *tunnelGatewayBridge {
	return &tunnelGatewayBridge{
		hub: hub,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (b *tunnelGatewayBridge) config() (baseURL, secret string, ok bool) {
	baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("DOOPS_TUNNEL_GATEWAY_URL")), "/")
	secret = strings.TrimSpace(os.Getenv("DOOPS_TUNNEL_GATEWAY_SECRET"))
	if baseURL == "" || secret == "" {
		return "", "", false
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", false
	}
	return baseURL, secret, true
}

// doopsTunnelID produces a deterministic DNS-label-safe tunnel ID (<= 63 chars)
// for a DoOps (cluster, instance) target so it works in both path and subdomain
// routing modes on tunnel-gateway.
func doopsTunnelID(cluster, instance string) string {
	sanitize := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		var out strings.Builder
		prevDash := false
		for i := 0; i < len(s); i++ {
			c := s[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
				out.WriteByte(c)
				prevDash = false
			} else if !prevDash && out.Len() > 0 {
				out.WriteByte('-')
				prevDash = true
			}
		}
		return strings.Trim(out.String(), "-")
	}
	id := "doops-" + sanitize(cluster) + "-" + sanitize(instance)
	if len(id) > 55 {
		id = strings.TrimRight(id[:55], "-")
	}
	return id
}

func (b *tunnelGatewayBridge) Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := b.hub.authenticateUser(r)
	if err != nil {
		b.hub.writeUserAuthError(w, r, err)
		return
	}
	sub := strings.TrimPrefix(r.URL.Path, "/v1/tunnels")
	sub = strings.TrimPrefix(sub, "/")
	switch {
	case sub == "status":
		b.handleStatus(w, r, auth)
	case sub == "preview-grant":
		b.handlePreviewGrant(w, r, auth)
	case sub == "agent-token":
		b.handleAgentToken(w, r, auth)
	case sub == "activity":
		b.handleActivity(w, r, auth)
	case sub == "edge-routes" || strings.HasPrefix(sub, "edge-routes/"):
		b.handleEdgeRoutes(w, r, auth, strings.TrimPrefix(sub, "edge-routes"))
	case strings.HasSuffix(sub, "/status") && !strings.Contains(strings.TrimSuffix(sub, "/status"), "/"):
		b.handleTunnelIDStatus(w, r, auth, strings.TrimSuffix(sub, "/status"))
	case strings.HasSuffix(sub, "/preview-grant") && !strings.Contains(strings.TrimSuffix(sub, "/preview-grant"), "/"):
		b.handleTunnelIDPreviewGrant(w, r, auth, strings.TrimSuffix(sub, "/preview-grant"))
	case sub != "" && !strings.Contains(sub, "/") && r.Method == http.MethodDelete:
		b.handleDeleteTunnel(w, r, auth, sub)
	default:
		agentserver.WriteDoopsError(w, http.StatusNotFound, "", agentserver.DoopsErrorResponse{
			Error: "not_found", Code: "not_found", Message: "unknown tunnel endpoint",
		})
	}
}

func (b *tunnelGatewayBridge) handleStatus(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	cluster := strings.TrimSpace(r.URL.Query().Get("cluster"))
	instance := strings.TrimSpace(r.URL.Query().Get("instance"))
	if !monitorID(cluster) || !monitorID(instance) {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_target", Code: "invalid_target", Message: "请提供有效的 cluster 和 instance"})
		return
	}
	if !b.hub.targetStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "tunnel_forbidden", Code: "tunnel_forbidden", Message: "当前账号无权访问该目标的隧道端口"})
		return
	}
	tunnelID := doopsTunnelID(cluster, instance)
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteJSONHTTP(w, map[string]interface{}{
			"configured": false,
			"tunnelId":   tunnelID,
			"connected":  false,
			"ports":      []interface{}{},
			"reason":     "tunnel_gateway_not_configured",
		})
		return
	}
	statusBody, code, err := b.doJSON(r.Context(), http.MethodGet, baseURL+"/api/v1/tunnels/"+url.PathEscape(tunnelID)+"/status", secret, nil)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	if code < 200 || code >= 300 {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_error", Code: "tunnel_gateway_error", Message: fmt.Sprintf("隧道网关返回 HTTP %d", code)})
		return
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(statusBody, &payload); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_invalid_response", Code: "tunnel_gateway_invalid_response", Message: "隧道网关响应格式无效"})
		return
	}
	payload["configured"] = true
	if healthBody, hCode, hErr := b.doJSON(r.Context(), http.MethodGet, baseURL+"/healthz", "", nil); hErr == nil && hCode == http.StatusOK {
		var health map[string]interface{}
		if json.Unmarshal(healthBody, &health) == nil {
			if origin, ok := health["publicOrigin"].(string); ok && origin != "" {
				payload["publicOrigin"] = origin
			}
			if mode, ok := health["routingMode"].(string); ok && mode != "" {
				payload["routingMode"] = mode
			}
		}
	}
	agentserver.WriteJSONHTTP(w, payload)
}

func (b *tunnelGatewayBridge) handlePreviewGrant(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	var req struct {
		Cluster    string `json:"cluster"`
		Instance   string `json:"instance"`
		Port       int    `json:"port"`
		Path       string `json:"path"`
		MountKind  string `json:"mountKind"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_request", Code: "invalid_request", Message: "请求体不是有效 JSON"})
		return
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	if !monitorID(req.Cluster) || !monitorID(req.Instance) {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_target", Code: "invalid_target", Message: "请提供有效的 cluster 和 instance"})
		return
	}
	if req.Port <= 0 || req.Port > 65535 {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_port", Code: "invalid_port", Message: "端口必须在 1-65535 之间"})
		return
	}
	if !b.hub.targetStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "tunnel_forbidden", Code: "tunnel_forbidden", Message: "当前账号无权访问该目标的在线预览"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	path := strings.TrimSpace(req.Path)
	if path == "" || !strings.HasPrefix(path, "/") {
		path = "/"
	}
	mountKind := strings.TrimSpace(req.MountKind)
	if mountKind == "" {
		mountKind = "app-live"
	}
	tunnelID := doopsTunnelID(req.Cluster, req.Instance)
	body, code, err := b.doJSON(r.Context(), http.MethodPost, baseURL+"/api/v1/tunnels/"+url.PathEscape(tunnelID)+"/preview-grant", secret, map[string]interface{}{
		"port":       req.Port,
		"path":       path,
		"userId":     auth.UserID,
		"tenantId":   req.Cluster,
		"mountKind":  mountKind,
		"ttlSeconds": req.TTLSeconds,
	})
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	if code < 200 || code >= 300 {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_grant_failed", Code: "tunnel_grant_failed", Message: fmt.Sprintf("签发在线访问票据失败（HTTP %d）", code)})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleAgentToken(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	var req struct {
		Cluster    string `json:"cluster"`
		Instance   string `json:"instance"`
		TunnelID   string `json:"tunnelId"`
		TenantID   string `json:"tenantId"`
		OwnerID    string `json:"ownerId"`
		Mode       string `json:"mode"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_request", Code: "invalid_request", Message: "请求体不是有效 JSON"})
		return
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	req.TunnelID = strings.TrimSpace(req.TunnelID)
	isAdmin := b.hub.adminStore.UserIsPlatformAdmin(auth.UserID)
	if !isAdmin {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员可签发隧道 Agent 接入令牌"})
		return
	}

	var tunnelID, tenantID, ownerID, mode string
	if req.TunnelID != "" {
		// Upstream platform integration mode (e.g. AgentCloud dynamic worker Pods)
		tunnelID = req.TunnelID
		tenantID = strings.TrimSpace(req.TenantID)
		ownerID = strings.TrimSpace(req.OwnerID)
		if ownerID == "" {
			ownerID = auth.UserID
		}
		mode = strings.TrimSpace(req.Mode)
		if mode == "" {
			mode = "loopback"
		}
	} else {
		if !monitorID(req.Cluster) || !monitorID(req.Instance) {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_target", Code: "invalid_target", Message: "请提供有效的 cluster 和 instance"})
			return
		}
		tunnelID = doopsTunnelID(req.Cluster, req.Instance)
		tenantID = req.Cluster
		ownerID = auth.UserID
		mode = "both"
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	body, code, err := b.doJSON(r.Context(), http.MethodPost, baseURL+"/api/v1/tunnels/agent-token", secret, map[string]interface{}{
		"tunnelId":   tunnelID,
		"tenantId":   tenantID,
		"ownerId":    ownerID,
		"mode":       mode,
		"ttlSeconds": req.TTLSeconds,
	})
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	if code < 200 || code >= 300 {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_token_failed", Code: "tunnel_token_failed", Message: fmt.Sprintf("签发隧道令牌失败（HTTP %d）", code)})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleActivity(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	if !b.hub.adminStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员或集成服务账号可查询隧道活跃度"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	body, code, err := b.doJSON(r.Context(), http.MethodGet, baseURL+"/api/v1/tunnels/activity", secret, nil)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleTunnelIDStatus(w http.ResponseWriter, r *http.Request, auth TokenAuth, tunnelID string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	if !b.hub.adminStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员或集成服务账号可按 tunnelId 查询状态"})
		return
	}
	tunnelID = strings.TrimSpace(tunnelID)
	if tunnelID == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_tunnel_id", Code: "invalid_tunnel_id", Message: "tunnelId 不能为空"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	body, code, err := b.doJSON(r.Context(), http.MethodGet, baseURL+"/api/v1/tunnels/"+url.PathEscape(tunnelID)+"/status", secret, nil)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleTunnelIDPreviewGrant(w http.ResponseWriter, r *http.Request, auth TokenAuth, tunnelID string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	if !b.hub.adminStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员或集成服务账号可按 tunnelId 签发预览票据"})
		return
	}
	tunnelID = strings.TrimSpace(tunnelID)
	if tunnelID == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_tunnel_id", Code: "invalid_tunnel_id", Message: "tunnelId 不能为空"})
		return
	}
	var raw map[string]interface{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&raw); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_request", Code: "invalid_request", Message: "请求体不是有效 JSON"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	body, code, err := b.doJSON(r.Context(), http.MethodPost, baseURL+"/api/v1/tunnels/"+url.PathEscape(tunnelID)+"/preview-grant", secret, raw)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleDeleteTunnel(w http.ResponseWriter, r *http.Request, auth TokenAuth, tunnelID string) {
	if !b.hub.adminStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员或集成服务账号可销毁隧道会话"})
		return
	}
	tunnelID = strings.TrimSpace(tunnelID)
	if tunnelID == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_tunnel_id", Code: "invalid_tunnel_id", Message: "tunnelId 不能为空"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	body, code, err := b.doJSON(r.Context(), http.MethodDelete, baseURL+"/api/v1/tunnels/"+url.PathEscape(tunnelID), secret, nil)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) handleEdgeRoutes(w http.ResponseWriter, r *http.Request, auth TokenAuth, suffix string) {
	if !b.hub.adminStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{Error: "admin_required", Code: "admin_required", Message: "仅平台管理员可管理边缘域名路由"})
		return
	}
	baseURL, secret, ok := b.config()
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_not_configured", Code: "tunnel_gateway_not_configured", Message: "尚未配置 DOOPS_TUNNEL_GATEWAY_URL 与 DOOPS_TUNNEL_GATEWAY_SECRET"})
		return
	}
	var targetURL string
	var reqPayload interface{}
	switch r.Method {
	case http.MethodGet:
		targetURL = baseURL + "/api/v1/edge/routes"
	case http.MethodPost:
		var raw map[string]interface{}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&raw); err != nil {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_request", Code: "invalid_request", Message: "请求体不是有效 JSON"})
			return
		}
		targetURL = baseURL + "/api/v1/edge/routes"
		reqPayload = raw
	case http.MethodDelete:
		hostname := strings.TrimPrefix(strings.TrimSpace(suffix), "/")
		if hostname == "" || strings.Contains(hostname, "/") {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{Error: "invalid_hostname", Code: "invalid_hostname", Message: "请提供要删除的域名"})
			return
		}
		targetURL = baseURL + "/api/v1/edge/routes/" + url.PathEscape(hostname)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		agentserver.WriteDoopsError(w, http.StatusMethodNotAllowed, "", agentserver.DoopsErrorResponse{Error: "method_not_allowed", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	body, code, err := b.doJSON(r.Context(), r.Method, targetURL, secret, reqPayload)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{Error: "tunnel_gateway_unreachable", Code: "tunnel_gateway_unreachable", Message: "无法连接隧道网关：" + agentserver.RedactSecretText(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (b *tunnelGatewayBridge) doJSON(ctx context.Context, method, targetURL, secret string, payload interface{}) ([]byte, int, error) {
	var bodyReader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}
