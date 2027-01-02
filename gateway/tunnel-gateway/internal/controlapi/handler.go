package controlapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/user/doops/tunnel-gateway/internal/auth"
	"github.com/user/doops/tunnel-gateway/internal/config"
	"github.com/user/doops/tunnel-gateway/internal/hub"
	"github.com/user/doops/tunnel-gateway/internal/l7preview"
	"github.com/user/doops/tunnel-gateway/internal/store"
)

type Handler struct {
	Cfg    config.Config
	Tokens *auth.TokenManager
	Store  store.Store
	Hub    *hub.Hub
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", h.handleHealthz)
	mux.HandleFunc("POST /api/v1/tunnels/agent-token", h.requireControlAuth(h.handleIssueAgentToken))
	mux.HandleFunc("GET /api/v1/tunnels/activity", h.requireControlAuth(h.handleTunnelActivity))
	mux.HandleFunc("GET /api/v1/tunnels/{tunnelId}/status", h.requireControlAuth(h.handleTunnelStatus))
	mux.HandleFunc("POST /api/v1/tunnels/{tunnelId}/preview-grant", h.requireControlAuth(h.handleIssuePreviewGrant))
	mux.HandleFunc("DELETE /api/v1/tunnels/{tunnelId}", h.requireControlAuth(h.handleDeleteTunnel))

	// L4 Edge Route Management (DoOps Edge compatible hot-reload routes)
	mux.HandleFunc("GET /api/v1/edge/routes", h.requireControlAuth(h.handleListEdgeRoutes))
	mux.HandleFunc("POST /api/v1/edge/routes", h.requireControlAuth(h.handleUpsertEdgeRoute))
	mux.HandleFunc("DELETE /api/v1/edge/routes/{hostname}", h.requireControlAuth(h.handleDeleteEdgeRoute))
}

func (h *Handler) requireControlAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		presented := ""
		if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			presented = strings.TrimSpace(authz[7:])
		}
		if presented == "" {
			presented = strings.TrimSpace(r.Header.Get("X-Tunnel-Secret"))
		}
		if h.Cfg.ControlSecret == "" || subtle.ConstantTimeCompare([]byte(presented), []byte(h.Cfg.ControlSecret)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	tunnels, sessions, streams := h.Hub.Totals()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"routingMode":   h.Cfg.RoutingMode,
		"publicOrigin":  h.Cfg.PublicOrigin,
		"activeTunnels": tunnels,
		"sessions":      sessions,
		"activeStreams": streams,
	})
}

func (h *Handler) handleIssueAgentToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TunnelID   string `json:"tunnelId"`
		TenantID   string `json:"tenantId"`
		OwnerID    string `json:"ownerId"`
		Mode       string `json:"mode"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	req.TunnelID = strings.TrimSpace(req.TunnelID)
	if req.TunnelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tunnelId is required"})
		return
	}
	ttl := h.Cfg.DefaultAgentTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
		if ttl > 24*time.Hour {
			ttl = 24 * time.Hour
		}
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "both"
	}
	token, exp, err := h.Tokens.IssueAgentToken(req.TunnelID, req.TenantID, req.OwnerID, mode, ttl)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	connectURL := h.Cfg.AgentConnectBaseURL
	if connectURL == "" {
		connectURL = h.Cfg.PublicOrigin
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tunnelId":   req.TunnelID,
		"token":      token,
		"connectUrl": connectURL,
		"expiresAt":  exp.Format(time.RFC3339),
	})
}

func (h *Handler) handleTunnelActivity(w http.ResponseWriter, _ *http.Request) {
	snap := h.Hub.ActivitySnapshot()
	formatted := make(map[string]string, len(snap))
	for id, ts := range snap {
		formatted[id] = ts.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"activity": formatted,
	})
}

func (h *Handler) handleTunnelStatus(w http.ResponseWriter, r *http.Request) {
	tunnelID := strings.TrimSpace(r.PathValue("tunnelId"))
	if tunnelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tunnelId is required"})
		return
	}
	writeJSON(w, http.StatusOK, h.Hub.Status(tunnelID))
}

func (h *Handler) handleIssuePreviewGrant(w http.ResponseWriter, r *http.Request) {
	tunnelID := strings.TrimSpace(r.PathValue("tunnelId"))
	if tunnelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tunnelId is required"})
		return
	}
	var req struct {
		Port       int    `json:"port"`
		Path       string `json:"path"`
		UserID     string `json:"userId"`
		TenantID   string `json:"tenantId"`
		TTLSeconds int    `json:"ttlSeconds"`
		MountKind  string `json:"mountKind"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Port <= 0 || req.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "port must be 1..65535"})
		return
	}
	ttl := h.Cfg.DefaultGrantTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
		if ttl > 15*time.Minute {
			ttl = 15 * time.Minute
		}
	}
	basePath := strings.TrimSpace(req.Path)
	if basePath == "" || !strings.HasPrefix(basePath, "/") {
		basePath = "/"
	}
	bootstrapToken, exp, err := h.Tokens.IssuePreviewBootstrap(auth.PreviewClaims{
		TunnelID:   tunnelID,
		TargetPort: req.Port,
		BasePath:   basePath,
		UserID:     strings.TrimSpace(req.UserID),
		TenantID:   strings.TrimSpace(req.TenantID),
		Origin:     h.Cfg.PublicOrigin,
	}, ttl)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	previewURL, mode, err := l7preview.BuildPreviewBootstrapURLWithMount(h.Cfg, tunnelID, req.Port, basePath, bootstrapToken, req.MountKind)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tunnelId":    tunnelID,
		"port":        req.Port,
		"path":        basePath,
		"routingMode": mode,
		"previewUrl":  previewURL,
		"expiresAt":   exp.Format(time.RFC3339),
	})
}

func (h *Handler) handleDeleteTunnel(w http.ResponseWriter, r *http.Request) {
	tunnelID := strings.TrimSpace(r.PathValue("tunnelId"))
	if tunnelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tunnelId is required"})
		return
	}
	h.Store.RevokeTunnel(tunnelID)
	closed := h.Hub.DisconnectTunnel(tunnelID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"tunnelId":       tunnelID,
		"closedSessions": closed,
	})
}

func (h *Handler) handleListEdgeRoutes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version": h.Store.EdgeSnapshot().Version,
		"routes":  h.Store.ListEdgeRoutes(),
	})
}

func (h *Handler) handleUpsertEdgeRoute(w http.ResponseWriter, r *http.Request) {
	var route store.EdgeRoute
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&route); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(route.Hostname) == "" || (route.Enabled && (strings.TrimSpace(route.TunnelID) == "" || strings.TrimSpace(route.Backend) == "")) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hostname (and tunnelId/backend when enabled) required"})
		return
	}
	if strings.TrimSpace(route.ID) == "" {
		route.ID = "er_" + uuid.NewString()[:8]
	}
	saved := h.Store.UpsertEdgeRoute(route)
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) handleDeleteEdgeRoute(w http.ResponseWriter, r *http.Request) {
	hostname := strings.TrimSpace(r.PathValue("hostname"))
	if err := h.Store.DeleteEdgeRoute(hostname); err != nil {
		if errors.Is(err, store.ErrRouteNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "route not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hostname": hostname})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
