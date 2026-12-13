package l7preview

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/user/doops/tunnel-gateway/internal/auth"
	"github.com/user/doops/tunnel-gateway/internal/config"
	"github.com/user/doops/tunnel-gateway/internal/hub"
	"github.com/user/doops/tunnel-gateway/internal/store"
	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

const (
	PreviewCookiePrefix     = "__ac_preview"
	PreviewActiveCookieName = "__ac_preview_active"
	SameOriginSandboxPrefix = "/sandbox-preview"
	// SameOriginAppLivePrefix separates durable published container app traffic
	// from ephemeral development sandbox previews (/sandbox-preview).
	SameOriginAppLivePrefix = "/app-live"
	// SameOriginSandboxCSP strictly omits allow-same-origin so previewed pages
	// served on the primary workspace domain run in an opaque `Origin: null`
	// sandbox and can never access primary-domain localStorage, cookies, or APIs.
	SameOriginSandboxCSP = "sandbox allow-scripts allow-forms allow-popups allow-modals allow-downloads; frame-ancestors 'self'"
)

func previewCookieName(target routeTarget) string {
	if target.Mode == config.RoutingModeSubdomain {
		return PreviewCookiePrefix
	}
	var b strings.Builder
	b.WriteString(PreviewCookiePrefix)
	b.WriteByte('_')
	for i := 0; i < len(target.TunnelID); i++ {
		c := target.TunnelID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	b.WriteByte('_')
	b.WriteString(strconv.Itoa(target.Port))
	return b.String()
}

// Handler implements Mode B (L7 Authenticated HTTP/WebSocket Preview Proxy)
// supporting both single-domain path routing (/p/{tunnelId}/{port}/...) and
// subdomain isolation ({tunnelId}-{port}.{baseHost}/...).
//
// Because mux.Stream implements net.Conn, Go's stdlib httputil.ReverseProxy
// natively proxies HTTP/1.1, SSE, chunked uploads, Range downloads, and
// WebSocket upgrades directly over the multiplexed tunnel.
type Handler struct {
	Cfg    config.Config
	Tokens *auth.TokenManager
	Store  store.Store
	Hub    *hub.Hub
	Logger *slog.Logger

	semMu sync.Mutex
	sems  map[string]chan struct{}
}

func NewHandler(cfg config.Config, tokens *auth.TokenManager, st store.Store, h *hub.Hub, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default().With("component", "l7_preview")
	}
	return &Handler{
		Cfg:    cfg,
		Tokens: tokens,
		Store:  st,
		Hub:    h,
		Logger: logger,
		sems:   make(map[string]chan struct{}),
	}
}

type routeTarget struct {
	TunnelID   string
	Port       int
	SessionKey string             // opaque path session key in same-origin-sandbox mode
	Mode       config.RoutingMode // path, subdomain, or same-origin-sandbox
	Prefix     string             // "/p/{tunnelId}/{port}" or "/sandbox-preview/{sessionKey}"
	Upstream   string             // path forwarded to local service (always starts with "/")
	IsBoot     bool               // true for /__bootstrap
	CookiePath string             // cookie Path scope
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveTarget(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if target.IsBoot {
		h.handleBootstrap(w, r, target)
		return
	}
	h.handleProxy(w, r, target)
}

func (h *Handler) resolveTarget(r *http.Request) (routeTarget, bool) {
	// 0. Same-origin sandbox mode: /sandbox-preview/__bootstrap and /sandbox-preview/{sessionKey}/...
	// Never falls back to root-relative paths so primary-domain /assets/ and /api/ are untouched.
	if h.Cfg.RoutingMode == config.RoutingModeSameOriginSandbox || h.Cfg.RoutingMode == config.RoutingModeBoth {
		if rt, ok := parseSameOriginSandboxRoute(r.URL.Path); ok {
			return rt, true
		}
		if h.Cfg.RoutingMode == config.RoutingModeSameOriginSandbox {
			return routeTarget{}, false
		}
	}

	// 1. Path mode: /p/{tunnelId}/{port}/... (also accept /preview/{tunnelId}/{port}/...)
	if h.Cfg.RoutingMode == config.RoutingModePath || h.Cfg.RoutingMode == config.RoutingModeBoth {
		if rt, ok := parsePathRoute(r.URL.Path); ok {
			return rt, true
		}
		// Fallback for root-relative asset requests (e.g. Vite `/assets/app.js`) emitted by a
		// page loaded under `/p/{tunnelId}/{port}/...` when Referer carries that prefix.
		if rt, ok := parseRefererPathFallback(r); ok {
			return rt, true
		}
		// Fallback for nested CSS assets (`url(/fonts/...)`), SPA `history.pushState` fetches,
		// and Vite/Webpack HMR WebSocket upgrades (`/ws`, `/__vite_hmr`) where Referer either
		// lacks the `/p/{tunnelId}/{port}` prefix or is omitted. handleProxy still enforces the
		// signed JWT session cookie + store authorization for the resolved (tunnelId, port).
		if rt, ok := parseActiveCookieFallback(r); ok {
			return rt, true
		}
	}

	// 2. Subdomain mode: {tunnelId}-{port}.{publicHost}/...
	if h.Cfg.RoutingMode == config.RoutingModeSubdomain || h.Cfg.RoutingMode == config.RoutingModeBoth {
		if rt, ok := h.parseSubdomainRoute(r); ok {
			return rt, true
		}
	}

	return routeTarget{}, false
}

func parseSameOriginSandboxRoute(rawPath string) (routeTarget, bool) {
	var basePrefix string
	switch {
	case strings.HasPrefix(rawPath, SameOriginSandboxPrefix+"/"):
		basePrefix = SameOriginSandboxPrefix
	case strings.HasPrefix(rawPath, SameOriginAppLivePrefix+"/"):
		basePrefix = SameOriginAppLivePrefix
	default:
		return routeTarget{}, false
	}
	trimmed := strings.TrimPrefix(rawPath, basePrefix+"/")
	if trimmed == "" {
		return routeTarget{}, false
	}
	parts := strings.SplitN(trimmed, "/", 2)
	seg := strings.TrimSpace(parts[0])
	if seg == "__bootstrap" || seg == "__session" {
		return routeTarget{
			Mode:     config.RoutingModeSameOriginSandbox,
			Prefix:   basePrefix,
			Upstream: "/" + seg,
			IsBoot:   true,
		}, true
	}
	if len(seg) < 16 || len(seg) > 128 {
		return routeTarget{}, false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return routeTarget{}, false
		}
	}
	rest := "/"
	if len(parts) == 2 {
		rest = "/" + parts[1]
	}
	return routeTarget{
		SessionKey: seg,
		Mode:       config.RoutingModeSameOriginSandbox,
		Prefix:     basePrefix + "/" + seg,
		Upstream:   rest,
		IsBoot:     false,
	}, true
}

func generateOpaqueSessionKey() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "ps_" + hex.EncodeToString(buf), nil
}

func parsePathRoute(rawPath string) (routeTarget, bool) {
	var trimmed, mountPrefix string
	switch {
	case strings.HasPrefix(rawPath, "/app-live/p/"):
		trimmed = strings.TrimPrefix(rawPath, "/app-live/p/")
		mountPrefix = "/app-live/p"
	case strings.HasPrefix(rawPath, "/p/"):
		trimmed = strings.TrimPrefix(rawPath, "/p/")
		mountPrefix = "/p"
	case strings.HasPrefix(rawPath, "/preview/"):
		trimmed = strings.TrimPrefix(rawPath, "/preview/")
		mountPrefix = "/preview"
	default:
		return routeTarget{}, false
	}

	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 {
		return routeTarget{}, false
	}
	tunnelID := strings.TrimSpace(parts[0])
	portNum, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if tunnelID == "" || err != nil || portNum <= 0 || portNum > 65535 {
		return routeTarget{}, false
	}
	rest := "/"
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	prefix := mountPrefix + "/" + tunnelID + "/" + strconv.Itoa(portNum)
	isBoot := rest == "/__bootstrap" || rest == "/__session"
	return routeTarget{
		TunnelID:   tunnelID,
		Port:       portNum,
		Mode:       config.RoutingModePath,
		Prefix:     prefix,
		Upstream:   rest,
		IsBoot:     isBoot,
		CookiePath: prefix + "/",
	}, true
}

func parseRefererPathFallback(r *http.Request) (routeTarget, bool) {
	ref := strings.TrimSpace(r.Header.Get("Referer"))
	if ref == "" {
		return routeTarget{}, false
	}
	u, err := url.Parse(ref)
	if err != nil {
		return routeTarget{}, false
	}
	refTarget, ok := parsePathRoute(u.Path)
	if !ok || refTarget.IsBoot {
		return routeTarget{}, false
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/tunnel/") || r.URL.Path == "/healthz" {
		return routeTarget{}, false
	}
	upstream := r.URL.Path
	if upstream == "" {
		upstream = "/"
	}
	return routeTarget{
		TunnelID:   refTarget.TunnelID,
		Port:       refTarget.Port,
		Mode:       config.RoutingModePath,
		Prefix:     refTarget.Prefix,
		Upstream:   upstream,
		IsBoot:     false,
		CookiePath: "/",
	}, true
}

func parseActiveCookieFallback(r *http.Request) (routeTarget, bool) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/tunnel/") || p == "/healthz" ||
		strings.HasPrefix(p, "/p/") || strings.HasPrefix(p, "/preview/") {
		return routeTarget{}, false
	}
	c, err := r.Cookie(PreviewActiveCookieName)
	if err != nil {
		return routeTarget{}, false
	}
	raw := strings.TrimSpace(c.Value)
	sep := strings.LastIndexByte(raw, ':')
	if sep <= 0 || sep == len(raw)-1 {
		return routeTarget{}, false
	}
	tunnelID := strings.TrimSpace(raw[:sep])
	portNum, err := strconv.Atoi(strings.TrimSpace(raw[sep+1:]))
	if tunnelID == "" || err != nil || portNum <= 0 || portNum > 65535 {
		return routeTarget{}, false
	}
	for i := 0; i < len(tunnelID); i++ {
		ch := tunnelID[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			return routeTarget{}, false
		}
	}
	upstream := p
	if upstream == "" {
		upstream = "/"
	}
	return routeTarget{
		TunnelID:   tunnelID,
		Port:       portNum,
		Mode:       config.RoutingModePath,
		Prefix:     fmt.Sprintf("/p/%s/%d", tunnelID, portNum),
		Upstream:   upstream,
		IsBoot:     false,
		CookiePath: "/",
	}, true
}

func (h *Handler) parseSubdomainRoute(r *http.Request) (routeTarget, bool) {
	baseHost := strings.ToLower(strings.TrimSpace(h.Cfg.PublicHost))
	if baseHost == "" {
		return routeTarget{}, false
	}
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	// Strip optional port from both hosts if comparing hostnames without port
	baseHostOnly := stripPort(baseHost)
	reqHostOnly := stripPort(reqHost)
	suffix := "." + baseHostOnly
	if !strings.HasSuffix(reqHostOnly, suffix) {
		return routeTarget{}, false
	}
	label := strings.TrimSuffix(reqHostOnly, suffix)
	if label == "" || strings.Contains(label, ".") {
		return routeTarget{}, false
	}
	dash := strings.LastIndexByte(label, '-')
	if dash <= 0 || dash == len(label)-1 {
		return routeTarget{}, false
	}
	tunnelID := label[:dash]
	portNum, err := strconv.Atoi(label[dash+1:])
	if tunnelID == "" || err != nil || portNum <= 0 || portNum > 65535 {
		return routeTarget{}, false
	}
	upstream := r.URL.Path
	if upstream == "" {
		upstream = "/"
	}
	isBoot := upstream == "/__bootstrap" || upstream == "/__session"
	return routeTarget{
		TunnelID:   tunnelID,
		Port:       portNum,
		Mode:       config.RoutingModeSubdomain,
		Prefix:     "",
		Upstream:   upstream,
		IsBoot:     isBoot,
		CookiePath: "/",
	}, true
}

func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func (h *Handler) handleBootstrap(w http.ResponseWriter, r *http.Request, target routeTarget) {
	tokenStr := strings.TrimSpace(r.URL.Query().Get("token"))
	if tokenStr == "" {
		http.Error(w, "token_required", http.StatusUnauthorized)
		return
	}
	claims, err := h.Tokens.VerifyPreviewToken(tokenStr, auth.TokenTypePreviewBootstrap)
	if err != nil {
		http.Error(w, "invalid_token", http.StatusUnauthorized)
		return
	}
	if target.Mode == config.RoutingModeSameOriginSandbox {
		sessionKey, genErr := generateOpaqueSessionKey()
		if genErr != nil {
			http.Error(w, "session_issue_failed", http.StatusInternalServerError)
			return
		}
		exp := time.Now().UTC().Add(h.Cfg.DefaultSessionTTL)
		if h.Cfg.DefaultSessionTTL <= 0 && claims.ExpiresAt != nil {
			exp = claims.ExpiresAt.Time
		}
		if err := h.Store.RedeemBootstrap(claims.ID, store.PreviewSession{
			SessionID:  sessionKey,
			TunnelID:   claims.TunnelID,
			TargetPort: claims.TargetPort,
			UserID:     claims.UserID,
			TenantID:   claims.TenantID,
			ExpiresAt:  exp,
		}); err != nil {
			http.Error(w, "token_already_used", http.StatusUnauthorized)
			return
		}
		nextPath := sanitizeNextPath(r.URL.Query().Get("next"), claims.BasePath)
		mountBase := target.Prefix
		if mountBase == "" {
			mountBase = SameOriginSandboxPrefix
		}
		redirectTo := mountBase + "/" + sessionKey + nextPath
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox; frame-ancestors 'self'")
		http.Redirect(w, r, redirectTo, http.StatusFound)
		return
	}

	if !strings.EqualFold(claims.TunnelID, target.TunnelID) || claims.TargetPort != target.Port {
		http.Error(w, "token_target_mismatch", http.StatusForbidden)
		return
	}

	sessionID := uuid.NewString()
	sessionToken, exp, err := h.Tokens.IssuePreviewSession(claims, sessionID, h.Cfg.DefaultSessionTTL)
	if err != nil {
		http.Error(w, "session_issue_failed", http.StatusInternalServerError)
		return
	}
	if err := h.Store.RedeemBootstrap(claims.ID, store.PreviewSession{
		SessionID:  sessionID,
		TunnelID:   claims.TunnelID,
		TargetPort: claims.TargetPort,
		UserID:     claims.UserID,
		TenantID:   claims.TenantID,
		ExpiresAt:  exp,
	}); err != nil {
		http.Error(w, "token_already_used", http.StatusUnauthorized)
		return
	}

	isHTTPS := h.Cfg.PublicHTTPS || r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	sameSite := http.SameSiteLaxMode
	if isHTTPS {
		// SameSite=None is required so the isolated preview domain works inside an iframe
		// embedded in the primary workspace domain (e.g. tiantian.zjcm.edu.cn).
		sameSite = http.SameSiteNoneMode
	}

	cookiePath := target.CookiePath
	if target.Mode == config.RoutingModePath {
		// Scope cookie to "/" on the dedicated preview origin so Referer-based root-relative
		// asset fallbacks (e.g. Vite `/assets/...`) also authenticate seamlessly.
		cookiePath = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     previewCookieName(target),
		Value:    sessionToken,
		Path:     cookiePath,
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: sameSite,
		MaxAge:   int(h.Cfg.DefaultSessionTTL.Seconds()),
	})
	if target.Mode == config.RoutingModePath {
		// Routing hint cookie for root-relative SPA/CSS/WebSocket HMR requests whose Referer
		// omits `/p/{tunnelId}/{port}`. Still strictly gated by the signed JWT cookie above.
		http.SetCookie(w, &http.Cookie{
			Name:     PreviewActiveCookieName,
			Value:    fmt.Sprintf("%s:%d", target.TunnelID, target.Port),
			Path:     "/",
			HttpOnly: true,
			Secure:   isHTTPS,
			SameSite: sameSite,
			MaxAge:   int(h.Cfg.DefaultSessionTTL.Seconds()),
		})
	}

	nextPath := sanitizeNextPath(r.URL.Query().Get("next"), claims.BasePath)
	redirectTo := target.Prefix + nextPath
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, redirectTo, http.StatusFound)
}

func (h *Handler) handleProxy(w http.ResponseWriter, r *http.Request, target routeTarget) {
	isSameOriginSandbox := target.Mode == config.RoutingModeSameOriginSandbox
	if isSameOriginSandbox {
		sess, err := h.Store.LookupSession(target.SessionKey)
		if err != nil {
			w.Header().Set("Content-Security-Policy", SameOriginSandboxCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.Error(w, "preview_session_revoked", http.StatusUnauthorized)
			return
		}
		target.TunnelID = sess.TunnelID
		target.Port = sess.TargetPort
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, Accept, Range")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.Header().Set("Content-Security-Policy", SameOriginSandboxCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	} else {
		cookie, err := r.Cookie(previewCookieName(target))
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			http.Error(w, "preview_session_required", http.StatusUnauthorized)
			return
		}
		claims, err := h.Tokens.VerifyPreviewToken(cookie.Value, auth.TokenTypePreviewSession)
		if err != nil {
			http.Error(w, "invalid_preview_session", http.StatusUnauthorized)
			return
		}
		if !strings.EqualFold(claims.TunnelID, target.TunnelID) || claims.TargetPort != target.Port {
			http.Error(w, "preview_target_mismatch", http.StatusForbidden)
			return
		}
		if _, err := h.Store.AuthorizeSession(claims.SessionID, claims.TunnelID, claims.TargetPort); err != nil {
			http.Error(w, "preview_session_revoked", http.StatusUnauthorized)
			return
		}
	}

	entry := h.Hub.WaitForSession(r.Context(), target.TunnelID, h.Cfg.ReconnectGrace)
	if entry == nil {
		if isSameOriginSandbox {
			w.Header().Set("Content-Security-Policy", SameOriginSandboxCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}
		http.Error(w, "tunnel_target_offline", http.StatusBadGateway)
		return
	}
	h.Hub.TouchActivity(target.TunnelID, time.Now().UTC())

	release, ok := h.acquireTunnelSlot(r.Context(), target.TunnelID)
	if !ok {
		http.Error(w, "tunnel_target_busy", http.StatusTooManyRequests)
		return
	}
	defer release()

	destAddr := fmt.Sprintf("127.0.0.1:%d", target.Port)
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return entry.Session.OpenStream(dialCtx, mux.OpenRequest{
				Target: destAddr,
				Mode:   "http",
			}, nil)
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 0,
	}

	usePrefixRewrite := target.Mode == config.RoutingModePath || isSameOriginSandbox
	shouldRewriteHTML := usePrefixRewrite && h.Cfg.InjectBaseTag && r.URL.Query().Get("raw") != "1"
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme = "http"
			out.URL.Host = destAddr
			out.URL.Path = target.Upstream
			out.URL.RawPath = ""
			out.Host = destAddr
			if isSameOriginSandbox {
				// Never forward any primary-domain cookies into the sandboxed upstream app.
				out.Header.Del("Cookie")
			} else {
				stripPreviewCookie(out)
			}
			if shouldRewriteHTML && strings.Contains(strings.ToLower(out.Header.Get("Accept")), "text/html") {
				out.Header.Del("Accept-Encoding")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// Allow embedding inside the platform workspace iframe.
			resp.Header.Del("X-Frame-Options")
			if isSameOriginSandbox {
				// Enforce opaque Origin: null sandbox and prevent upstream apps from
				// overriding CSP or planting cookies on the primary workspace domain.
				resp.Header.Del("Set-Cookie")
				resp.Header.Set("Content-Security-Policy", SameOriginSandboxCSP)
				resp.Header.Set("X-Content-Type-Options", "nosniff")
				resp.Header.Set("Referrer-Policy", "no-referrer")
				resp.Header.Set("Access-Control-Allow-Origin", "*")
				resp.Header.Set("Cross-Origin-Resource-Policy", "cross-origin")
			} else {
				resp.Header.Set("Referrer-Policy", "same-origin")
			}
			if usePrefixRewrite {
				rewriteRelativeRedirect(resp, target.Prefix)
				if shouldRewriteHTML {
					injectBaseHrefIfHTML(resp, target.Prefix+"/")
				}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, proxyErr error) {
			h.Logger.Debug("l7 preview proxy error", "tunnel_id", target.TunnelID, "port", target.Port, "error", proxyErr)
			if isSameOriginSandbox {
				rw.Header().Set("Content-Security-Policy", SameOriginSandboxCSP)
				rw.Header().Set("X-Content-Type-Options", "nosniff")
			}
			http.Error(rw, "preview_upstream_error: "+proxyErr.Error(), http.StatusBadGateway)
		},
	}

	rp.ServeHTTP(w, r)
}

func (h *Handler) acquireTunnelSlot(ctx context.Context, tunnelID string) (func(), bool) {
	h.semMu.Lock()
	sem, ok := h.sems[tunnelID]
	if !ok {
		sem = make(chan struct{}, h.Cfg.MaxStreamsPerTunnel)
		h.sems[tunnelID] = sem
	}
	h.semMu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	case <-ctx.Done():
		return func() {}, false
	default:
		return func() {}, false
	}
}

func sanitizeNextPath(raw, fallback string) string {
	cand := strings.TrimSpace(raw)
	if cand == "" {
		cand = strings.TrimSpace(fallback)
	}
	if cand == "" {
		return "/"
	}
	if !strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "//") || strings.Contains(cand, "..") {
		return "/"
	}
	return cand
}

func stripPreviewCookie(req *http.Request) {
	cookies := req.Cookies()
	if len(cookies) == 0 {
		return
	}
	kept := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name == PreviewCookiePrefix || strings.HasPrefix(c.Name, PreviewCookiePrefix+"_") {
			continue
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	if len(kept) == 0 {
		req.Header.Del("Cookie")
	} else {
		req.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

func rewriteRelativeRedirect(resp *http.Response, prefix string) {
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" || !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
		return
	}
	if strings.HasPrefix(loc, prefix+"/") || loc == prefix {
		return
	}
	resp.Header.Set("Location", prefix+loc)
}

const maxHTMLRewriteBytes = 4 << 20 // 4 MiB safety cap

func injectBaseHrefIfHTML(resp *http.Response, baseHref string) {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/html") {
		return
	}
	if resp.Header.Get("Content-Encoding") != "" {
		return
	}
	if resp.ContentLength > maxHTMLRewriteBytes {
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLRewriteBytes+1))
	_ = resp.Body.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	if len(body) > maxHTMLRewriteBytes {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	lower := bytes.ToLower(body)
	if bytes.Contains(lower, []byte("<base ")) || bytes.Contains(lower, []byte("<base>")) {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return
	}

	tag := []byte(fmt.Sprintf(`<base href="%s">`, baseHref))
	var rewritten []byte
	if idx := bytes.Index(lower, []byte("<head>")); idx >= 0 {
		pos := idx + len("<head>")
		rewritten = make([]byte, 0, len(body)+len(tag))
		rewritten = append(rewritten, body[:pos]...)
		rewritten = append(rewritten, tag...)
		rewritten = append(rewritten, body[pos:]...)
	} else if idx := bytes.Index(lower, []byte("<head ")); idx >= 0 {
		if closeRel := bytes.IndexByte(lower[idx:], '>'); closeRel >= 0 {
			pos := idx + closeRel + 1
			rewritten = make([]byte, 0, len(body)+len(tag))
			rewritten = append(rewritten, body[:pos]...)
			rewritten = append(rewritten, tag...)
			rewritten = append(rewritten, body[pos:]...)
		}
	}
	if rewritten == nil {
		rewritten = append(tag, body...)
	}
	resp.Body = io.NopCloser(bytes.NewReader(rewritten))
	resp.ContentLength = int64(len(rewritten))
	resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
}

// BuildPreviewBootstrapURL constructs the full public URL for an ephemeral dev sandbox preview token.
func BuildPreviewBootstrapURL(cfg config.Config, tunnelID string, port int, nextPath, bootstrapToken string) (string, string, error) {
	return BuildPreviewBootstrapURLWithMount(cfg, tunnelID, port, nextPath, bootstrapToken, "sandbox-preview")
}

// BuildPreviewBootstrapURLWithMount constructs a bootstrap URL under either:
//   - "sandbox-preview" (default): ephemeral dev sandbox preview (/sandbox-preview or /p/{tunnelId}/{port})
//   - "app-live": durable published container app launch (/app-live or /app-live/p/{tunnelId}/{port})
func BuildPreviewBootstrapURLWithMount(cfg config.Config, tunnelID string, port int, nextPath, bootstrapToken, mountKind string) (string, string, error) {
	baseOrigin := strings.TrimRight(cfg.PublicOrigin, "/")
	if baseOrigin == "" {
		return "", "", fmt.Errorf("TUNNEL_PUBLIC_ORIGIN is not configured")
	}
	nextPath = sanitizeNextPath(nextPath, "/")
	qs := url.Values{}
	qs.Set("token", bootstrapToken)
	if nextPath != "/" {
		qs.Set("next", nextPath)
	}

	isAppLive := strings.EqualFold(strings.TrimSpace(mountKind), "app-live")

	if cfg.RoutingMode == config.RoutingModeSameOriginSandbox {
		prefix := SameOriginSandboxPrefix
		if isAppLive {
			prefix = SameOriginAppLivePrefix
		}
		return fmt.Sprintf("%s%s/__bootstrap?%s", baseOrigin, prefix, qs.Encode()), string(config.RoutingModeSameOriginSandbox), nil
	}

	if cfg.RoutingMode == config.RoutingModeSubdomain {
		u, err := url.Parse(baseOrigin)
		if err != nil {
			return "", "", err
		}
		podOrigin := fmt.Sprintf("%s://%s-%d.%s", u.Scheme, strings.ToLower(tunnelID), port, u.Host)
		return podOrigin + "/__bootstrap?" + qs.Encode(), string(config.RoutingModeSubdomain), nil
	}

	if isAppLive {
		return fmt.Sprintf("%s/app-live/p/%s/%d/__bootstrap?%s", baseOrigin, url.PathEscape(tunnelID), port, qs.Encode()), string(config.RoutingModePath), nil
	}
	// Default to path mode (works on single preview origin like https://preview-tiantian.zjcm.edu.cn)
	return fmt.Sprintf("%s/p/%s/%d/__bootstrap?%s", baseOrigin, url.PathEscape(tunnelID), port, qs.Encode()), string(config.RoutingModePath), nil
}
