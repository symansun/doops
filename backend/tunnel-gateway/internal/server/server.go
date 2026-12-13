package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/user/doops/tunnel-gateway/internal/auth"
	"github.com/user/doops/tunnel-gateway/internal/config"
	"github.com/user/doops/tunnel-gateway/internal/controlapi"
	"github.com/user/doops/tunnel-gateway/internal/hub"
	"github.com/user/doops/tunnel-gateway/internal/l4edge"
	"github.com/user/doops/tunnel-gateway/internal/l7preview"
	"github.com/user/doops/tunnel-gateway/internal/store"
	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

type Server struct {
	Cfg        config.Config
	Tokens     *auth.TokenManager
	Store      store.Store
	Hub        *hub.Hub
	ControlAPI *controlapi.Handler
	L7Preview  *l7preview.Handler
	L4Edge     *l4edge.Listener
	Logger     *slog.Logger
}

func New(cfg config.Config, st store.Store, logger *slog.Logger) (*Server, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if st == nil {
		st = store.NewMemoryStore()
	}
	if logger == nil {
		logger = slog.Default().With("component", "tunnel_gateway")
	}
	tokens := auth.NewTokenManager(cfg.TokenSecret, cfg.TokenIssuer)
	h := hub.New()
	ctrl := &controlapi.Handler{
		Cfg:    cfg,
		Tokens: tokens,
		Store:  st,
		Hub:    h,
	}
	l7 := l7preview.NewHandler(cfg, tokens, st, h, logger.With("plane", "l7"))
	l4 := &l4edge.Listener{
		Hub:           h,
		Store:         st,
		ProxyProtocol: cfg.L4ProxyProtocol,
		HelloTimeout:  cfg.L4HelloTimeout,
		MaxConns:      cfg.L4MaxConns,
		MaxConnsPerIP: cfg.L4MaxConnsPerIP,
		Logger:        logger.With("plane", "l4"),
	}
	return &Server{
		Cfg:        cfg,
		Tokens:     tokens,
		Store:      st,
		Hub:        h,
		ControlAPI: ctrl,
		L7Preview:  l7,
		L4Edge:     l4,
		Logger:     logger,
	}, nil
}

// PublicHandler serves Agent WebSocket ingress (/tunnel/ws), L7 Preview proxy
// (/p/..., /preview/..., or subdomain), and optionally Control API when ControlListenAddr is empty.
func (s *Server) PublicHandler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /tunnel/ws", s.handleAgentWS)
	if s.Cfg.ControlListenAddr == "" {
		s.ControlAPI.Register(m)
	} else {
		m.HandleFunc("GET /healthz", s.handlePublicHealth)
	}
	m.Handle("/", s.L7Preview)
	return m
}

// ControlHandler serves only internal Control API endpoints when split onto a private listener.
func (s *Server) ControlHandler() http.Handler {
	m := http.NewServeMux()
	s.ControlAPI.Register(m)
	return m
}

func (s *Server) handlePublicHealth(w http.ResponseWriter, r *http.Request) {
	tunnels, sessions, streams := s.Hub.Totals()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(mux.EncodeJSON(map[string]any{
		"status":        "ok",
		"routingMode":   s.Cfg.RoutingMode,
		"activeTunnels": tunnels,
		"sessions":      sessions,
		"activeStreams": streams,
	}))
}

func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	tokenStr := ""
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		tokenStr = strings.TrimSpace(authz[7:])
	}
	if tokenStr == "" {
		tokenStr = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if tokenStr == "" {
		http.Error(w, "agent token required", http.StatusUnauthorized)
		return
	}
	claims, err := s.Tokens.VerifyAgentToken(tokenStr)
	if err != nil {
		http.Error(w, "invalid agent token", http.StatusUnauthorized)
		return
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  64 * 1024,
		WriteBufferSize: 64 * 1024,
		CheckOrigin:     func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.Logger.Warn("agent ws upgrade failed", "tunnel_id", claims.TunnelID, "error", err)
		return
	}

	tunnelID := claims.TunnelID
	sess := mux.NewSession(r.Context(), conn, mux.SessionOptions{
		Logger: s.Logger.With("tunnel_id", tunnelID),
		OnPorts: func(ports []mux.DetectedPort) {
			s.Hub.UpdatePorts(tunnelID, ports)
		},
	})
	entry := &hub.SessionEntry{
		Session:     sess,
		TunnelID:    tunnelID,
		TenantID:    claims.TenantID,
		OwnerID:     claims.OwnerID,
		ConnectedAt: time.Now().UTC(),
	}
	sess.Start()
	s.Hub.Register(entry)
	s.Logger.Info("tunnel agent connected", "tunnel_id", tunnelID, "tenant_id", claims.TenantID)

	sess.Wait()
	s.Hub.Unregister(entry)
	s.Logger.Info("tunnel agent disconnected", "tunnel_id", tunnelID)
}

func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 3)

	pubSrv := &http.Server{
		Addr:              s.Cfg.ListenAddr,
		Handler:           s.PublicHandler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		s.Logger.Info("tunnel-gateway listening", "addr", s.Cfg.ListenAddr, "routing_mode", s.Cfg.RoutingMode, "public_origin", s.Cfg.PublicOrigin)
		if err := pubSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	var ctrlSrv *http.Server
	if s.Cfg.ControlListenAddr != "" {
		ctrlSrv = &http.Server{
			Addr:              s.Cfg.ControlListenAddr,
			Handler:           s.ControlHandler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		go func() {
			s.Logger.Info("tunnel-gateway control API listening", "addr", s.Cfg.ControlListenAddr)
			if err := ctrlSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	if s.Cfg.L4ListenAddr != "" {
		ln, err := net.Listen("tcp", s.Cfg.L4ListenAddr)
		if err != nil {
			return err
		}
		go func() {
			s.Logger.Info("tunnel-gateway L4 edge listener ready", "addr", s.Cfg.L4ListenAddr, "proxy_protocol", s.Cfg.L4ProxyProtocol)
			if err := s.L4Edge.Serve(ctx, ln); err != nil {
				errCh <- err
			}
		}()
	}

	if ms, ok := s.Store.(*store.MemoryStore); ok {
		go func() {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					bootstraps, sessions := ms.SweepExpired(time.Now().UTC())
					if bootstraps > 0 || sessions > 0 {
						s.Logger.Debug("swept expired tunnel preview store entries", "bootstraps", bootstraps, "sessions", sessions)
					}
				}
			}
		}()
	}

	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = pubSrv.Shutdown(shutdownCtx)
	if ctrlSrv != nil {
		_ = ctrlSrv.Shutdown(shutdownCtx)
	}
	return nil
}
