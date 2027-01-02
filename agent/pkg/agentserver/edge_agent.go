package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type EdgeAgentOptions struct {
	AllowList   string
	MaxConns    int
	DialTimeout time.Duration
}

func ServeEdgeWebSocket(conn *websocket.Conn, opts EdgeAgentOptions) {
	allow, err := ParseEdgeBackendAllow(opts.AllowList)
	if err != nil {
		_ = conn.Close()
		return
	}
	if opts.MaxConns <= 0 {
		opts.MaxConns = defaultEdgeMaxAgentConns
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = Timeouts.EdgeDialTimeout
	}
	agent := &EdgeAgentTunnel{
		Ws:          NewEdgeWSSession(conn),
		Allow:       allow,
		MaxConns:    opts.MaxConns,
		DialTimeout: opts.DialTimeout,
		Backends:    make(map[uint32]net.Conn),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go agent.Ws.Writer(ctx)
	go agent.Ws.PingLoop(ctx)
	go agent.expireOpening(ctx)
	agent.Ws.ReadLoop(agent.HandleFrame)
	cancel()
	agent.CloseAll()
	agent.Ws.Close()
}

type EdgeAgentTunnel struct {
	Ws          *EdgeWSSession                    `json:"-" yaml:"-"`
	Allow       *edgeBackendAllow                 `json:"-" yaml:"-"`
	MaxConns    int                               `json:"-" yaml:"-"`
	DialTimeout time.Duration                     `json:"-" yaml:"-"`
	Routes      atomic.Pointer[EdgeRouteSnapshot] `json:"-" yaml:"-"`
	mu          sync.Mutex
	Backends    map[uint32]net.Conn `json:"-" yaml:"-"`
}

func (a *EdgeAgentTunnel) expireOpening(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.Ws.Closed:
			return
		case now := <-ticker.C:
			a.Ws.Sched.ExpireOpening(now)
		}
	}
}

func (a *EdgeAgentTunnel) HandleFrame(frame EdgeFrame) error {
	switch frame.Type {
	case EdgeFrameRoutes:
		return a.applyRoutes(frame.Payload)
	case EdgeFrameOpen:
		return a.openBackend(frame)
	case EdgeFrameData:
		if _, err := a.Ws.Sched.HandleRemote(frame); err != nil {
			return err
		}
		if conn := a.lookup(frame.ConnID); conn != nil {
			if _, err := conn.Write(frame.Payload); err != nil {
				_ = a.Ws.Sched.LocalClose(frame.ConnID, EdgeCloseUpstreamFailure, err.Error())
				a.drop(frame.ConnID)
			}
		}
		return nil
	case EdgeFrameShutdown:
		action, err := a.Ws.Sched.HandleRemote(frame)
		if err != nil {
			return err
		}
		if conn := a.lookup(frame.ConnID); conn != nil && action == EdgeActionCloseWrite {
			CloseWrite(conn)
		}
		if action == EdgeActionClose {
			a.drop(frame.ConnID)
		}
		return nil
	case EdgeFrameClose:
		action, err := a.Ws.Sched.HandleRemote(frame)
		if err != nil {
			return err
		}
		if action == EdgeActionClose {
			a.drop(frame.ConnID)
		}
		return nil
	default:
		_, err := a.Ws.Sched.HandleRemote(frame)
		return err
	}
}

func (a *EdgeAgentTunnel) applyRoutes(payload []byte) error {
	var wire struct {
		Version int64       `json:"version"`
		Routes  []EdgeRoute `json:"routes"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		return err
	}
	snapshot, err := NewEdgeRouteSnapshot(wire.Version, wire.Routes)
	if err != nil {
		return err
	}
	a.Routes.Store(snapshot)
	return nil
}

func (a *EdgeAgentTunnel) openBackend(frame EdgeFrame) error {
	routeID, _, err := decodeEdgeOpenPayload(frame.Payload)
	if err != nil {
		return err
	}
	if _, err := a.Ws.Sched.Accept(frame.ConnID); err != nil {
		return err
	}
	snapshot := a.Routes.Load()
	if snapshot == nil {
		return a.reject(frame.ConnID, edgeCloseRouteForbidden, "no routes")
	}
	route, found := snapshot.byID(routeID)
	if !found || !route.Enabled || route.Backend == "" {
		return a.reject(frame.ConnID, edgeCloseRouteForbidden, "route not authorized")
	}
	if !a.Allow.Permits(route.Backend) {
		return a.reject(frame.ConnID, edgeCloseRouteForbidden, "backend not allowed")
	}
	if a.liveBackends() >= a.MaxConns {
		return a.reject(frame.ConnID, edgeCloseQuotaExceeded, "agent conn quota")
	}
	dialer := net.Dialer{Timeout: a.DialTimeout, KeepAlive: 30 * time.Second}
	backend, err := dialer.Dial("tcp", route.Backend)
	if err != nil {
		reason := edgeCloseBackendRefused
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			reason = EdgeCloseBackendTimeout
		}
		return a.reject(frame.ConnID, reason, err.Error())
	}
	EnableTCPKeepAlive(backend)
	if err := a.Ws.Sched.EnqueueControl(EdgeFrame{Type: edgeFrameOpenAck, ConnID: frame.ConnID}); err != nil {
		_ = backend.Close()
		return err
	}
	if conn, status := a.Ws.Sched.Lookup(frame.ConnID); status == edgeIDLive {
		_ = conn.OnOpenAck()
	}
	a.attach(frame.ConnID, backend)
	go a.pipeBackend(frame.ConnID, backend)
	return nil
}

func (a *EdgeAgentTunnel) reject(id uint32, reason edgeCloseReason, detail string) error {
	_ = a.Ws.Sched.LocalClose(id, reason, detail)
	return nil
}

func (a *EdgeAgentTunnel) pipeBackend(id uint32, conn net.Conn) {
	defer a.drop(id)
	PipeEdgeTCP(context.Background(), a.Ws, id, conn)
}

func (a *EdgeAgentTunnel) attach(id uint32, conn net.Conn) {
	a.mu.Lock()
	a.Backends[id] = conn
	a.mu.Unlock()
}

func (a *EdgeAgentTunnel) lookup(id uint32) net.Conn {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Backends[id]
}

func (a *EdgeAgentTunnel) drop(id uint32) {
	a.mu.Lock()
	conn := a.Backends[id]
	delete(a.Backends, id)
	a.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (a *EdgeAgentTunnel) CloseAll() {
	a.mu.Lock()
	conns := make([]net.Conn, 0, len(a.Backends))
	for id, conn := range a.Backends {
		conns = append(conns, conn)
		delete(a.Backends, id)
	}
	a.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (a *EdgeAgentTunnel) liveBackends() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.Backends)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
