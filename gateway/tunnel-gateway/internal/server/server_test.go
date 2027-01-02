package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/user/doops/tunnel-gateway/internal/config"
	"github.com/user/doops/tunnel-gateway/internal/store"
	"github.com/user/doops/tunnel-gateway/pkg/guard"
	"github.com/user/doops/tunnel-gateway/pkg/mux"
	"github.com/user/doops/tunnel-gateway/pkg/tunnelclient"
)

func TestTunnelGatewayEndToEndPathSubdomainWSReservedAndRevoke(t *testing.T) {
	// 1. Start a real local user app (HTML + relative redirect + SSE + WebSocket echo) AND a simulated reserved model proxy.
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fraction-island.html":
			if r.Header.Get("Cookie") != "" && strings.Contains(r.Header.Get("Cookie"), "__ac_preview") {
				http.Error(w, "gateway cookie leaked to upstream app!", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><head><title>Fraction Island</title></head><body><h1>24 Stars</h1><script src="game.js"></script></body></html>`)
		case "/assets/app.js":
			if r.Header.Get("Cookie") != "" && strings.Contains(r.Header.Get("Cookie"), "__ac_preview") {
				http.Error(w, "gateway cookie leaked to upstream asset!", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = io.WriteString(w, `console.log("spa-asset-ok");`)
		case "/old-entry":
			http.Redirect(w, r, "/fraction-island.html", http.StatusFound)
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: tick-1\n\n")
			flusher.Flush()
			_, _ = io.WriteString(w, "data: tick-2\n\n")
			flusher.Flush()
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			mt, msg, err := conn.ReadMessage()
			if err == nil {
				_ = conn.WriteMessage(mt, append([]byte("ws-echo:"), msg...))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer appSrv.Close()
	appPort := appSrv.Listener.Addr().(*net.TCPAddr).Port

	reservedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "INTERNAL_SECRET_PROXY")
	}))
	defer reservedSrv.Close()
	reservedPort := reservedSrv.Listener.Addr().(*net.TCPAddr).Port

	// 2. Start tunnel-gateway (routingMode = both so we test both path & subdomain modes).
	var gwServer *httptest.Server
	cfg := config.Config{
		ControlSecret:       "ctrl-secret-32-bytes",
		TokenSecret:         "jwt-secret-32-bytes-signing-key",
		RoutingMode:         config.RoutingModeBoth,
		InjectBaseTag:       true,
		DefaultGrantTTL:     2 * time.Minute,
		DefaultSessionTTL:   10 * time.Minute,
		ReconnectGrace:      2 * time.Second,
		MaxStreamsPerTunnel: 32,
	}
	gw, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	gwServer = httptest.NewServer(gw.PublicHandler())
	defer gwServer.Close()

	// Update gateway public origin to match httptest listener.
	gw.Cfg.PublicOrigin = gwServer.URL
	gw.Cfg.PublicHost = strings.TrimPrefix(gwServer.URL, "http://")
	gw.ControlAPI.Cfg = gw.Cfg
	gw.L7Preview.Cfg = gw.Cfg

	// 3. Mint agent token via Control API.
	tokenResp := controlPostJSON(t, gwServer.URL+"/api/v1/tunnels/agent-token", cfg.ControlSecret, map[string]any{
		"tunnelId": "wrk_game_01",
		"tenantId": "317736629945518",
		"ownerId":  "17",
	})
	agentToken := tokenResp["token"].(string)
	if agentToken == "" {
		t.Fatalf("expected non-empty agent token: %+v", tokenResp)
	}

	// 4. Start outbound tunnel-agent reserving Workbench, MCP, AND simulated localModelProxy port!
	policy := guard.NewLoopbackPolicy(8900, 19000, reservedPort)
	agent, err := tunnelclient.New(tunnelclient.Options{
		GatewayURL:       gwServer.URL,
		Token:            agentToken,
		Conns:            2,
		Policy:           policy,
		PortScanInterval: 50 * time.Millisecond,
		PortScanner: func(reserved map[uint16]struct{}) []mux.DetectedPort {
			return []mux.DetectedPort{{Port: appPort, Protocol: "http", Address: fmt.Sprintf("127.0.0.1:%d", appPort)}}
		},
	})
	if err != nil {
		t.Fatalf("tunnelclient.New: %v", err)
	}
	agentCtx, agentCancel := context.WithCancel(context.Background())
	defer agentCancel()
	go func() { _ = agent.Run(agentCtx) }()

	// Wait until both agent connections & port report are visible via Control API status.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := controlGetJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_game_01/status", cfg.ControlSecret)
		ports, _ := st["ports"].([]any)
		if st["connected"] == true && len(ports) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	st := controlGetJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_game_01/status", cfg.ControlSecret)
	if st["connected"] != true {
		t.Fatalf("expected agent connected, got %+v", st)
	}

	// 5. Issue preview grant for appPort and verify path mode bootstrap -> Cookie -> HTML (<base> injected) -> replay rejected!
	grantResp := controlPostJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_game_01/preview-grant", cfg.ControlSecret, map[string]any{
		"port":     appPort,
		"path":     "/fraction-island.html",
		"userId":   "17",
		"tenantId": "317736629945518",
	})
	previewURL := grantResp["previewUrl"].(string)
	if !strings.Contains(previewURL, fmt.Sprintf("/p/wrk_game_01/%d/__bootstrap?", appPort)) || !strings.Contains(previewURL, "token=") {
		t.Fatalf("unexpected path previewUrl: %q", previewURL)
	}

	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	res, err := browser.Get(previewURL)
	if err != nil {
		t.Fatalf("browser preview GET failed: %v", err)
	}
	htmlBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on preview page, got %d: %s", res.StatusCode, string(htmlBody))
	}
	wantBase := fmt.Sprintf(`<base href="/p/wrk_game_01/%d/">`, appPort)
	if !strings.Contains(string(htmlBody), wantBase) || !strings.Contains(string(htmlBody), "24 Stars") {
		t.Fatalf("expected HTML with injected base tag %q, got: %s", wantBase, string(htmlBody))
	}

	// Replay of the one-time bootstrap URL MUST fail with 401!
	replayRes, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(previewURL)
	if err != nil {
		t.Fatalf("replay GET failed: %v", err)
	}
	_ = replayRes.Body.Close()
	if replayRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bootstrap replay, got %d", replayRes.StatusCode)
	}

	// 6. Relative redirect is rewritten to stay inside /p/wrk_game_01/<port>/.
	noRedirBrowser := &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	redirRes, err := noRedirBrowser.Get(fmt.Sprintf("%s/p/wrk_game_01/%d/old-entry", gwServer.URL, appPort))
	if err != nil {
		t.Fatalf("redirect GET failed: %v", err)
	}
	_ = redirRes.Body.Close()
	wantLoc := fmt.Sprintf("/p/wrk_game_01/%d/fraction-island.html", appPort)
	if redirRes.StatusCode != http.StatusFound || redirRes.Header.Get("Location") != wantLoc {
		t.Fatalf("expected 302 Location=%q, got %d Location=%q", wantLoc, redirRes.StatusCode, redirRes.Header.Get("Location"))
	}

	// 7. SSE streaming works unbuffered.
	sseRes, err := browser.Get(fmt.Sprintf("%s/p/wrk_game_01/%d/events", gwServer.URL, appPort))
	if err != nil {
		t.Fatalf("SSE GET failed: %v", err)
	}
	scanner := bufio.NewScanner(sseRes.Body)
	var sseLines []string
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			sseLines = append(sseLines, line)
		}
	}
	_ = sseRes.Body.Close()
	if len(sseLines) != 2 || sseLines[0] != "data: tick-1" || sseLines[1] != "data: tick-2" {
		t.Fatalf("unexpected SSE lines: %+v", sseLines)
	}

	// 8. Real WebSocket upgrade + echo through mux.Stream via stdlib ReverseProxy!
	wsURL := fmt.Sprintf("ws%s/p/wrk_game_01/%d/ws", strings.TrimPrefix(gwServer.URL, "http"), appPort)
	parsedGW, _ := url.Parse(gwServer.URL)
	wsHeaders := http.Header{}
	for _, c := range jar.Cookies(parsedGW) {
		wsHeaders.Add("Cookie", c.Name+"="+c.Value)
	}
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, wsHeaders)
	if err != nil {
		t.Fatalf("tunneled WebSocket dial failed: %v", err)
	}
	if err := wsConn.WriteMessage(websocket.TextMessage, []byte("hello-game")); err != nil {
		t.Fatalf("ws write failed: %v", err)
	}
	_, echoMsg, err := wsConn.ReadMessage()
	_ = wsConn.Close()
	if err != nil || string(echoMsg) != "ws-echo:hello-game" {
		t.Fatalf("unexpected ws echo: err=%v msg=%q", err, string(echoMsg))
	}

	// 8b. Root-relative SPA/CSS asset & WebSocket HMR without `/p/{tunnelId}/{port}` prefix or Referer
	// route seamlessly via __ac_preview_active while still enforcing the signed session cookie.
	assetRes, err := browser.Get(gwServer.URL + "/assets/app.js")
	if err != nil {
		t.Fatalf("root-relative SPA asset GET failed: %v", err)
	}
	assetBody, _ := io.ReadAll(assetRes.Body)
	_ = assetRes.Body.Close()
	if assetRes.StatusCode != http.StatusOK || !strings.Contains(string(assetBody), "spa-asset-ok") {
		t.Fatalf("expected root-relative SPA asset 200, got %d: %s", assetRes.StatusCode, string(assetBody))
	}
	rootWSURL := fmt.Sprintf("ws%s/ws", strings.TrimPrefix(gwServer.URL, "http"))
	rootWSConn, _, err := websocket.DefaultDialer.Dial(rootWSURL, wsHeaders)
	if err != nil {
		t.Fatalf("root-relative WebSocket HMR dial failed: %v", err)
	}
	_ = rootWSConn.WriteMessage(websocket.TextMessage, []byte("hmr-ping"))
	_, rootEcho, err := rootWSConn.ReadMessage()
	_ = rootWSConn.Close()
	if err != nil || string(rootEcho) != "ws-echo:hmr-ping" {
		t.Fatalf("unexpected root-relative ws echo: err=%v msg=%q", err, string(rootEcho))
	}

	// 8c. Forged __ac_preview_active cookie WITHOUT a signed session cookie MUST fail closed with 401.
	forgedReq, _ := http.NewRequest(http.MethodGet, gwServer.URL+"/assets/app.js", nil)
	forgedReq.AddCookie(&http.Cookie{Name: "__ac_preview_active", Value: fmt.Sprintf("wrk_game_01:%d", appPort)})
	forgedRes, err := http.DefaultClient.Do(forgedReq)
	if err != nil {
		t.Fatalf("forged active cookie request failed: %v", err)
	}
	_ = forgedRes.Body.Close()
	if forgedRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged __ac_preview_active without signed session cookie, got %d", forgedRes.StatusCode)
	}

	// 9. Attempting to preview a reserved internal port (e.g. localModelProxy) MUST be blocked by agent guard!
	resGrant := controlPostJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_game_01/preview-grant", cfg.ControlSecret, map[string]any{
		"port": reservedPort,
		"path": "/",
	})
	resJar, _ := cookiejar.New(nil)
	resClient := &http.Client{Jar: resJar}
	blockedRes, err := resClient.Get(resGrant["previewUrl"].(string))
	if err != nil {
		t.Fatalf("reserved port request failed: %v", err)
	}
	blockedBody, _ := io.ReadAll(blockedRes.Body)
	_ = blockedRes.Body.Close()
	if blockedRes.StatusCode != http.StatusBadGateway || strings.Contains(string(blockedBody), "INTERNAL_SECRET_PROXY") {
		t.Fatalf("expected reserved internal port to be blocked with 502, got %d: %s", blockedRes.StatusCode, string(blockedBody))
	}

	// 10. DELETE /api/v1/tunnels/{tunnelId} immediately revokes preview sessions and disconnects agent.
	delReq, _ := http.NewRequest(http.MethodDelete, gwServer.URL+"/api/v1/tunnels/wrk_game_01", nil)
	delReq.Header.Set("Authorization", "Bearer "+cfg.ControlSecret)
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil || delRes.StatusCode != http.StatusOK {
		t.Fatalf("delete tunnel failed: err=%v res=%v", err, delRes)
	}
	_ = delRes.Body.Close()

	revokedRes, err := browser.Get(fmt.Sprintf("%s/p/wrk_game_01/%d/fraction-island.html", gwServer.URL, appPort))
	if err != nil {
		t.Fatalf("post-revoke GET failed: %v", err)
	}
	_ = revokedRes.Body.Close()
	if revokedRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after tunnel revocation, got %d", revokedRes.StatusCode)
	}
}

func TestTunnelGatewayL4TLSPassthroughSNIRoutingAndDeny(t *testing.T) {
	// 1. Start a local HTTPS backend with self-signed cert for "app.demo.test".
	cert := mustSelfSignedCert(t, "app.demo.test")
	tlsLn, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	defer tlsLn.Close()
	backendAddr := tlsLn.Addr().String()
	backendSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "l4-passthrough-ok:"+r.Host)
		}),
	}
	go func() { _ = backendSrv.Serve(tlsLn) }()
	defer backendSrv.Close()

	// 2. Start tunnel-gateway with L4 listener enabled (Mode A: DoOps Edge).
	l4Ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("l4 listen: %v", err)
	}
	defer l4Ln.Close()

	cfg := config.Config{
		ControlSecret:   "ctrl-l4",
		TokenSecret:     "jwt-l4",
		RoutingMode:     config.RoutingModePath,
		L4ProxyProtocol: false,
	}
	gw, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gwHTTP := httptest.NewServer(gw.PublicHandler())
	defer gwHTTP.Close()

	l4Ctx, l4Cancel := context.WithCancel(context.Background())
	defer l4Cancel()
	go func() { _ = gw.L4Edge.Serve(l4Ctx, l4Ln) }()

	// 3. Configure wildcard route "*.demo.test" AND disabled exact deny rule "grafana.demo.test".
	gw.Store.UpsertEdgeRoute(store.EdgeRoute{
		ID:       "r-deny",
		Hostname: "grafana.demo.test",
		Enabled:  false,
	})
	gw.Store.UpsertEdgeRoute(store.EdgeRoute{
		ID:       "r-wild",
		Hostname: "*.demo.test",
		TunnelID: "edge_demo_gw",
		Backend:  backendAddr,
		Enabled:  true,
	})

	// 4. Connect agent with explicit allowlist matching backendAddr (DoOps Edge mode).
	tokResp := controlPostJSON(t, gwHTTP.URL+"/api/v1/tunnels/agent-token", cfg.ControlSecret, map[string]any{
		"tunnelId": "edge_demo_gw",
		"mode":     "edge",
	})
	allowPolicy, err := guard.ParseAllowlistPolicy(backendAddr)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := tunnelclient.New(tunnelclient.Options{
		GatewayURL: gwHTTP.URL,
		Token:      tokResp["token"].(string),
		Policy:     allowPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentCtx, agentCancel := context.WithCancel(context.Background())
	defer agentCancel()
	go func() { _ = agent.Run(agentCtx) }()

	deadline := time.Now().Add(3 * time.Second)
	for gw.Hub.SelectLeastLoaded("edge_demo_gw") == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	// 5. Dial L4 listener with SNI="app.demo.test" -> TLS completes end-to-end with backend's cert!
	tlsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{ServerName: "app.demo.test", InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, l4Ln.Addr().String())
			},
		},
	}
	res, err := tlsClient.Get("https://app.demo.test/")
	if err != nil {
		t.Fatalf("L4 SNI passthrough GET failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(body) != "l4-passthrough-ok:app.demo.test" {
		t.Fatalf("unexpected L4 passthrough body: %q", string(body))
	}

	// 6. Denied exact route "grafana.demo.test" overrides wildcard and closes connection immediately.
	deniedClient := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{ServerName: "grafana.demo.test", InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, l4Ln.Addr().String())
			},
		},
	}
	if _, err := deniedClient.Get("https://grafana.demo.test/"); err == nil {
		t.Fatalf("expected denied exact SNI route grafana.demo.test to fail")
	}
}

func TestTunnelGatewaySameOriginSandboxMode(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			http.Error(w, "primary domain cookie leaked into sandbox upstream!", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/fraction-island.html":
			// Deliberately attempt to plant a cookie and weaken CSP/X-Frame-Options; gateway must override both.
			http.SetCookie(w, &http.Cookie{Name: "evil_cookie", Value: "pwned", Path: "/"})
			w.Header().Set("Content-Security-Policy", "default-src * 'unsafe-inline'")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><head><title>Sandbox Game</title></head><body><script src="game.js"></script></body></html>`)
		case "/game.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = io.WriteString(w, `console.log("same-origin-sandbox-ok");`)
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			mt, msg, err := conn.ReadMessage()
			if err == nil {
				_ = conn.WriteMessage(mt, append([]byte("sandbox-ws:"), msg...))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer appSrv.Close()
	appPort := appSrv.Listener.Addr().(*net.TCPAddr).Port

	cfg := config.Config{
		ControlSecret:       "ctrl-secret-same-origin",
		TokenSecret:         "jwt-secret-same-origin-32-bytes!",
		RoutingMode:         config.RoutingModeSameOriginSandbox,
		InjectBaseTag:       true,
		DefaultGrantTTL:     2 * time.Minute,
		DefaultSessionTTL:   10 * time.Minute,
		ReconnectGrace:      2 * time.Second,
		MaxStreamsPerTunnel: 32,
	}
	gw, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	gwServer := httptest.NewServer(gw.PublicHandler())
	defer gwServer.Close()
	gw.Cfg.PublicOrigin = gwServer.URL
	gw.Cfg.PublicHost = strings.TrimPrefix(gwServer.URL, "http://")
	gw.ControlAPI.Cfg = gw.Cfg
	gw.L7Preview.Cfg = gw.Cfg

	tokenResp := controlPostJSON(t, gwServer.URL+"/api/v1/tunnels/agent-token", cfg.ControlSecret, map[string]any{
		"tunnelId": "wrk_sandbox_01",
		"tenantId": "317736629945518",
	})
	agent, err := tunnelclient.New(tunnelclient.Options{
		GatewayURL:       gwServer.URL,
		Token:            tokenResp["token"].(string),
		Conns:            1,
		Policy:           guard.NewLoopbackPolicy(8900, 19000),
		PortScanInterval: 200 * time.Millisecond,
		StaticPorts:      []int{appPort},
	})
	if err != nil {
		t.Fatalf("tunnelclient.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = agent.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := controlGetJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_sandbox_01/status", cfg.ControlSecret)
		if connected, _ := st["connected"].(bool); connected {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	grant := controlPostJSON(t, gwServer.URL+"/api/v1/tunnels/wrk_sandbox_01/preview-grant", cfg.ControlSecret, map[string]any{
		"port": appPort,
		"path": "/fraction-island.html",
	})
	if grant["routingMode"] != "same-origin-sandbox" {
		t.Fatalf("expected routingMode=same-origin-sandbox, got %v", grant["routingMode"])
	}
	bootURL := grant["previewUrl"].(string)
	if !strings.Contains(bootURL, "/sandbox-preview/__bootstrap?") {
		t.Fatalf("unexpected bootstrap URL: %s", bootURL)
	}

	// Step 1: Bootstrap must redirect to /sandbox-preview/ps_<hex>/fraction-island.html with ZERO Set-Cookie!
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bootRes, err := noRedirect.Get(bootURL)
	if err != nil {
		t.Fatalf("bootstrap GET: %v", err)
	}
	_ = bootRes.Body.Close()
	if bootRes.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 from bootstrap, got %d", bootRes.StatusCode)
	}
	if len(bootRes.Cookies()) != 0 {
		t.Fatalf("same-origin-sandbox must NEVER set cookies on primary domain, got %+v", bootRes.Cookies())
	}
	loc := bootRes.Header.Get("Location")
	if !strings.HasPrefix(loc, "/sandbox-preview/ps_") || !strings.HasSuffix(loc, "/fraction-island.html") {
		t.Fatalf("unexpected sandbox redirect location: %q", loc)
	}

	// Replaying bootstrap token MUST fail closed with 401.
	replayRes, err := noRedirect.Get(bootURL)
	if err != nil {
		t.Fatalf("bootstrap replay: %v", err)
	}
	_ = replayRes.Body.Close()
	if replayRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bootstrap replay, got %d", replayRes.StatusCode)
	}

	// Step 2: Load sandboxed HTML with simulated primary-domain session cookie; verify strict CSP sandbox & cookie stripping.
	pageReq, _ := http.NewRequest(http.MethodGet, gwServer.URL+loc, nil)
	pageReq.AddCookie(&http.Cookie{Name: "amp_session", Value: "super-secret-primary-cookie"})
	pageRes, err := http.DefaultClient.Do(pageReq)
	if err != nil {
		t.Fatalf("sandbox HTML GET: %v", err)
	}
	pageBody, _ := io.ReadAll(pageRes.Body)
	_ = pageRes.Body.Close()
	if pageRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for sandbox HTML, got %d: %s", pageRes.StatusCode, string(pageBody))
	}
	csp := pageRes.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("expected strict CSP sandbox WITHOUT allow-same-origin, got %q", csp)
	}
	if pageRes.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected ACAO=* for Origin:null subresources, got %q", pageRes.Header.Get("Access-Control-Allow-Origin"))
	}
	if len(pageRes.Cookies()) != 0 {
		t.Fatalf("upstream Set-Cookie must be stripped, got %+v", pageRes.Cookies())
	}
	sessionPrefix := strings.TrimSuffix(loc, "/fraction-island.html")
	if !strings.Contains(string(pageBody), `<base href="`+sessionPrefix+`/">`) {
		t.Fatalf("expected injected base href %q in HTML: %s", sessionPrefix+"/", string(pageBody))
	}

	// Step 3: Relative asset + CORS preflight + WebSocket upgrade all work with ZERO cookies.
	assetRes, err := http.Get(gwServer.URL + sessionPrefix + "/game.js")
	if err != nil {
		t.Fatalf("sandbox asset GET: %v", err)
	}
	assetBody, _ := io.ReadAll(assetRes.Body)
	_ = assetRes.Body.Close()
	if assetRes.StatusCode != http.StatusOK || !strings.Contains(string(assetBody), "same-origin-sandbox-ok") {
		t.Fatalf("expected 200 sandbox asset, got %d: %s", assetRes.StatusCode, string(assetBody))
	}

	optReq, _ := http.NewRequest(http.MethodOptions, gwServer.URL+sessionPrefix+"/api/score", nil)
	optReq.Header.Set("Origin", "null")
	optReq.Header.Set("Access-Control-Request-Method", "POST")
	optRes, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("OPTIONS preflight: %v", err)
	}
	_ = optRes.Body.Close()
	if optRes.StatusCode != http.StatusNoContent || optRes.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected OPTIONS preflight: status=%d acao=%q", optRes.StatusCode, optRes.Header.Get("Access-Control-Allow-Origin"))
	}

	wsURL := "ws" + strings.TrimPrefix(gwServer.URL, "http") + sessionPrefix + "/ws"
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("sandbox WebSocket dial: %v", err)
	}
	_ = wsConn.WriteMessage(websocket.TextMessage, []byte("ping"))
	_, wsMsg, err := wsConn.ReadMessage()
	_ = wsConn.Close()
	if err != nil || string(wsMsg) != "sandbox-ws:ping" {
		t.Fatalf("unexpected sandbox ws echo: err=%v msg=%q", err, string(wsMsg))
	}

	// Step 4: Tunnel deletion immediately invalidates the opaque path session key -> 401.
	delReq, _ := http.NewRequest(http.MethodDelete, gwServer.URL+"/api/v1/tunnels/wrk_sandbox_01", nil)
	delReq.Header.Set("Authorization", "Bearer "+cfg.ControlSecret)
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil || delRes.StatusCode != http.StatusOK {
		t.Fatalf("delete tunnel: err=%v res=%v", err, delRes)
	}
	_ = delRes.Body.Close()

	revokedRes, err := http.Get(gwServer.URL + loc)
	if err != nil {
		t.Fatalf("revoked GET: %v", err)
	}
	_ = revokedRes.Body.Close()
	if revokedRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after tunnel revocation, got %d", revokedRes.StatusCode)
	}
}

func controlPostJSON(t *testing.T, targetURL, secret string, body any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", targetURL, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("POST %s returned %d: %s", targetURL, res.StatusCode, string(msg))
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", targetURL, err)
	}
	return out
}

func controlGetJSON(t *testing.T, targetURL, secret string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, targetURL, nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", targetURL, err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", targetURL, err)
	}
	return out
}

func mustSelfSignedCert(t *testing.T, dnsName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
