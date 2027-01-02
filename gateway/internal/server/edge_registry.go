package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gorilla/websocket"
	"github.com/user/doops/agent/pkg/agentserver"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultEdgeMaxSessionsPerTarget = 8

type EdgeRegistry struct {
	store edgeRoutePersistence

	mu          sync.Mutex
	sessions    map[string][]*edgeGatewaySession
	generations map[string]uint64
	routes      atomic.Pointer[agentserver.EdgeRouteSnapshot]
}

type edgeGatewaySession struct {
	cluster    string
	instance   string
	remote     string
	generation uint64
	ws         *agentserver.EdgeWSSession
	mu         sync.Mutex
	streams    map[uint32]net.Conn
}

func NewEdgeRegistry(store edgeRoutePersistence) (*EdgeRegistry, error) {
	if store == nil {
		return nil, errors.New("gateway store is required")
	}
	registry := &EdgeRegistry{
		store:       store,
		sessions:    make(map[string][]*edgeGatewaySession),
		generations: make(map[string]uint64),
	}
	if err := registry.Reload(); err != nil {
		return nil, err
	}
	return registry, nil
}

func (r *EdgeRegistry) Reload() error {
	snapshot, err := r.store.LoadEdgeRouteSnapshot()
	if err != nil {
		return err
	}
	r.routes.Store(snapshot)
	r.mu.Lock()
	sessions := make([]*edgeGatewaySession, 0)
	for _, list := range r.sessions {
		sessions = append(sessions, list...)
	}
	r.mu.Unlock()
	for _, session := range sessions {
		session.pushRoutes(snapshot)
	}
	return nil
}

func (r *EdgeRegistry) Snapshot() *agentserver.EdgeRouteSnapshot {
	return r.routes.Load()
}

func (r *EdgeRegistry) SessionCount(cluster, instance string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions[tunnelKey(cluster, instance)])
}

func (r *EdgeRegistry) Pick(cluster, instance string) *edgeGatewaySession {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.sessions[tunnelKey(cluster, instance)]
	var best *edgeGatewaySession
	for _, session := range list {
		select {
		case <-session.ws.Closed:
			continue
		default:
		}
		if best == nil || session.ws.Sched.BudgetUsed() < best.ws.Sched.BudgetUsed() {
			best = session
		}
	}
	return best
}

func (h *GatewayHub) HandleEdgeConnect(w http.ResponseWriter, r *http.Request) {
	cluster := strings.TrimSpace(r.URL.Query().Get("cluster"))
	instance := strings.TrimSpace(r.URL.Query().Get("instance"))
	if cluster == "" || instance == "" {
		http.Error(w, "cluster and instance are required", http.StatusBadRequest)
		return
	}
	rt := hubRuntimeStore(h)
	if rt == nil {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:   "edge_enrollment_unavailable",
			Code:    "edge_enrollment_unavailable",
			Message: "Edge enrollment requires initialized store",
		})
		return
	}
	enrollment, err := rt.VerifyEdgeEnrollment(bearerToken(r), cluster, instance)
	if err != nil {
		recordAgentConnectRejected(rt, h.opts.ConsoleForwardSecret, h.securityAudit, r, "edge", cluster, instance, "edge_enrollment_auth_failed")
		agentserver.WriteDoopsError(w, http.StatusUnauthorized, `Bearer realm="doops-edge"`, agentserver.DoopsErrorResponse{
			Error:      "unauthorized",
			Code:       "edge_enrollment_auth_failed",
			AuthDomain: "edge_enrollment",
			Message:    "Edge enrollment token is missing, invalid, expired, revoked, or bound to another target",
			NextAction: "Use the active enrollment token issued for this exact cluster and instance; do not use a Gateway user token or managed credential",
		})
		return
	}
	if h.edge.SessionCount(cluster, instance) >= defaultEdgeMaxSessionsPerTarget {
		http.Error(w, "too many edge sessions", http.StatusConflict)
		return
	}
	remoteAddr := requestClientIP(r, h.opts.ConsoleForwardSecret, time.Now().UTC())
	if remoteAddr == "" {
		remoteAddr = r.RemoteAddr
	}
	conn, err := agentserver.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[gateway] edge websocket upgrade failed: %v", err)
		return
	}
	session := newEdgeGatewaySession(cluster, instance, remoteAddr, conn)
	if err := h.edge.register(session); err != nil {
		log.Printf("[gateway] edge register failed: %s: %v", tunnelKey(cluster, instance), err)
		session.ws.Close()
		return
	}
	_ = enrollment
	session.pushRoutes(h.edge.Snapshot())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go session.ws.Writer(ctx)
	go session.ws.PingLoop(ctx)
	go session.expireOpening(ctx)
	session.ws.ReadLoop(session.handleFrame)
	cancel()
	h.edge.unregister(session)
}

func newEdgeGatewaySession(cluster, instance, remote string, conn *websocket.Conn) *edgeGatewaySession {
	return &edgeGatewaySession{
		cluster:  cluster,
		instance: instance,
		remote:   remote,
		ws:       agentserver.NewEdgeWSSession(conn),
		streams:  make(map[uint32]net.Conn),
	}
}

func (s *edgeGatewaySession) pushRoutes(snapshot *agentserver.EdgeRouteSnapshot) {
	if snapshot == nil {
		return
	}
	payload, err := json.Marshal(struct {
		Version int64                   `json:"version"`
		Routes  []agentserver.EdgeRoute `json:"routes"`
	}{Version: snapshot.Version, Routes: snapshot.ForTarget(s.cluster, s.instance)})
	if err != nil || len(payload) == 0 {
		return
	}
	_ = s.ws.Sched.EnqueueControl(agentserver.EdgeFrame{Type: agentserver.EdgeFrameRoutes, ConnID: agentserver.EdgeControlConnID, Payload: payload})
}

func (s *edgeGatewaySession) attach(id uint32, conn net.Conn) {
	s.mu.Lock()
	s.streams[id] = conn
	s.mu.Unlock()
}

func (s *edgeGatewaySession) detach(id uint32) net.Conn {
	s.mu.Lock()
	conn := s.streams[id]
	delete(s.streams, id)
	s.mu.Unlock()
	return conn
}

func (s *edgeGatewaySession) lookup(id uint32) net.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams[id]
}

func (s *edgeGatewaySession) closeAll() {
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.streams))
	for id, conn := range s.streams {
		conns = append(conns, conn)
		delete(s.streams, id)
	}
	s.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (s *edgeGatewaySession) expireOpening(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ws.Closed:
			return
		case now := <-ticker.C:
			s.ws.Sched.ExpireOpening(now)
		}
	}
}

func (s *edgeGatewaySession) handleFrame(frame agentserver.EdgeFrame) error {
	switch frame.Type {
	case agentserver.EdgeFrameRoutes, agentserver.EdgeFrameStats:
		return nil
	case agentserver.EdgeFrameData:
		if _, err := s.ws.Sched.HandleRemote(frame); err != nil {
			return err
		}
		if conn := s.lookup(frame.ConnID); conn != nil {
			if _, err := conn.Write(frame.Payload); err != nil {
				_ = s.ws.Sched.LocalClose(frame.ConnID, agentserver.EdgeCloseUpstreamFailure, err.Error())
				if detached := s.detach(frame.ConnID); detached != nil {
					_ = detached.Close()
				}
			}
		}
		return nil
	case agentserver.EdgeFrameShutdown:
		action, err := s.ws.Sched.HandleRemote(frame)
		if err != nil {
			return err
		}
		if conn := s.lookup(frame.ConnID); conn != nil && action == agentserver.EdgeActionCloseWrite {
			agentserver.CloseWrite(conn)
		}
		if action == agentserver.EdgeActionClose {
			if conn := s.detach(frame.ConnID); conn != nil {
				_ = conn.Close()
			}
		}
		return nil
	case agentserver.EdgeFrameClose:
		action, err := s.ws.Sched.HandleRemote(frame)
		if err != nil {
			return err
		}
		if action == agentserver.EdgeActionClose {
			if conn := s.detach(frame.ConnID); conn != nil {
				_ = conn.Close()
			}
		}
		return nil
	default:
		_, err := s.ws.Sched.HandleRemote(frame)
		return err
	}
}

func (s *edgeGatewaySession) pipePublic(ctx context.Context, id uint32, conn net.Conn) {
	defer func() {
		if detached := s.detach(id); detached != nil {
			_ = detached.Close()
		}
	}()
	agentserver.PipeEdgeTCP(ctx, s.ws, id, conn)
}

func (r *EdgeRegistry) register(session *edgeGatewaySession) error {
	r.mu.Lock()
	key := tunnelKey(session.cluster, session.instance)
	defer r.mu.Unlock()
	count := len(r.sessions[key])
	if count >= defaultEdgeMaxSessionsPerTarget {
		return errors.New("too many edge sessions")
	}
	generation := r.generations[key] + 1
	if err := r.store.MarkEdgeAgentOnline(session.cluster, session.instance, session.remote, count+1, generation); err != nil {
		return err
	}
	r.generations[key] = generation
	session.generation = generation
	r.sessions[key] = append(r.sessions[key], session)
	return nil
}

func (r *EdgeRegistry) unregister(session *edgeGatewaySession) {
	session.ws.Close()
	session.closeAll()
	r.mu.Lock()
	key := tunnelKey(session.cluster, session.instance)
	list := r.sessions[key]
	filtered := list[:0]
	for _, item := range list {
		if item != session {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == 0 {
		delete(r.sessions, key)
	} else {
		r.sessions[key] = filtered
	}
	if len(filtered) == 0 {
		_ = r.store.MarkEdgeAgentOffline(session.cluster, session.instance, 0)
	} else {
		latest := filtered[len(filtered)-1]
		_ = r.store.MarkEdgeAgentOnline(latest.cluster, latest.instance, latest.remote, len(filtered), latest.generation)
	}
	r.mu.Unlock()
}
