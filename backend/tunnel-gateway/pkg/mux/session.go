package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	defaultPingInterval  = 15 * time.Second
	defaultPongTimeout   = 45 * time.Second
	defaultWriteTimeout  = 30 * time.Second
	defaultOpenTimeout   = 10 * time.Second
	defaultMaxStreams    = 256
)

// AcceptFunc handles an inbound stream opened by the peer (Gateway -> Agent).
// If it returns a CloseReason != CloseNormal or error, Session sends CLOSE immediately.
type AcceptFunc func(ctx context.Context, stream *Stream, req OpenRequest) (CloseReason, error)

// SessionOptions configures a multiplexed WebSocket tunnel session.
type SessionOptions struct {
	MaxChunk     int
	MaxStreams   int
	MemBudget    int64
	Quantum      int
	QueueCap     int
	Quarantine   time.Duration
	PingInterval time.Duration
	PongTimeout  time.Duration
	WriteTimeout time.Duration
	OpenTimeout  time.Duration
	Accept       AcceptFunc
	OnPorts      func(ports []DetectedPort)
	Logger       *slog.Logger
}

// Session multiplexes bidirectional *Stream connections over a single WebSocket.
type Session struct {
	ctx    context.Context
	cancel context.CancelFunc
	conn   *websocket.Conn
	sched  *Scheduler
	logger *slog.Logger

	maxChunk     int
	maxStreams   int
	quarantine   time.Duration
	pingInterval time.Duration
	pongTimeout  time.Duration
	writeTimeout time.Duration
	openTimeout  time.Duration
	accept       AcceptFunc
	onPorts      func(ports []DetectedPort)

	mu            sync.RWMutex
	streams       map[uint32]*Stream
	quarantined   map[uint32]time.Time
	nextID        uint32
	ports         []DetectedPort
	closed        atomic.Bool
	activeStreams atomic.Int64
	done          chan struct{}
	closeOnce     sync.Once
}

func NewSession(parent context.Context, conn *websocket.Conn, opts SessionOptions) *Session {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	maxChunk := opts.MaxChunk
	if maxChunk <= 0 {
		maxChunk = DefaultMaxChunk
	}
	maxStreams := opts.MaxStreams
	if maxStreams <= 0 {
		maxStreams = defaultMaxStreams
	}
	quarantine := opts.Quarantine
	if quarantine <= 0 {
		quarantine = DefaultQuarantine
	}
	pingInt := opts.PingInterval
	if pingInt <= 0 {
		pingInt = defaultPingInterval
	}
	pongTimeout := opts.PongTimeout
	if pongTimeout <= 0 {
		pongTimeout = defaultPongTimeout
	}
	writeTimeout := opts.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = defaultWriteTimeout
	}
	openTimeout := opts.OpenTimeout
	if openTimeout <= 0 {
		openTimeout = defaultOpenTimeout
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	sched := NewScheduler(SchedulerOptions{
		QueueCap: opts.QueueCap,
		Quantum:  opts.Quantum,
		Budget:   opts.MemBudget,
	})
	s := &Session{
		ctx:          ctx,
		cancel:       cancel,
		conn:         conn,
		sched:        sched,
		logger:       log,
		maxChunk:     maxChunk,
		maxStreams:   maxStreams,
		quarantine:   quarantine,
		pingInterval: pingInt,
		pongTimeout:  pongTimeout,
		writeTimeout: writeTimeout,
		openTimeout:  openTimeout,
		accept:       opts.Accept,
		onPorts:      opts.OnPorts,
		streams:      make(map[uint32]*Stream),
		quarantined:  make(map[uint32]time.Time),
		done:         make(chan struct{}),
	}
	return s
}

// Start launches the reader, writer, and keepalive loops. Call Wait or <-Done() to wait for termination.
func (s *Session) Start() {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.writeLoop()
	}()
	go func() {
		defer wg.Done()
		s.readLoop()
	}()
	go func() {
		wg.Wait()
		s.Close()
		close(s.done)
	}()
}

func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Wait() { <-s.done }

func (s *Session) IsClosed() bool { return s.closed.Load() }

func (s *Session) ActiveStreams() int64 { return s.activeStreams.Load() }

func (s *Session) InflightBytes() int64 { return s.sched.BudgetUsed() }

func (s *Session) Ports() []DetectedPort {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DetectedPort, len(s.ports))
	copy(out, s.ports)
	return out
}

func (s *Session) SendPorts(ports []DetectedPort) error {
	return s.sched.EnqueueControl(Frame{
		Type:    FramePorts,
		ConnID:  ControlConnID,
		Payload: EncodeJSON(PortsPayload{Ports: ports}),
	})
}

// OpenStream opens a new multiplexed stream to target on the remote peer and waits for OPEN_ACK.
// If initialPayload is non-empty (e.g. L4 TLS ClientHello), it is sent optimistically right after OPEN.
func (s *Session) OpenStream(ctx context.Context, req OpenRequest, initialPayload []byte) (*Stream, error) {
	if s.closed.Load() {
		return nil, ErrSessionClosed
	}
	id, err := s.allocateID()
	if err != nil {
		return nil, err
	}
	st := newStream(id, s, req.Target, false)
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	s.streams[id] = st
	s.mu.Unlock()
	s.activeStreams.Add(1)
	s.sched.RegisterStream(id)

	if err := s.sched.EnqueueControl(Frame{
		Type:    FrameOpen,
		ConnID:  id,
		Payload: EncodeJSON(req),
	}); err != nil {
		s.releaseStream(id)
		return nil, err
	}
	if len(initialPayload) > 0 {
		if _, err := st.Write(initialPayload); err != nil {
			st.CloseWithReason(CloseUpstreamFailure, err.Error())
			return nil, err
		}
	}

	openCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		openCtx, cancel = context.WithTimeout(ctx, s.openTimeout)
		defer cancel()
	}
	if err := st.waitOpenAck(openCtx); err != nil {
		st.CloseWithReason(CloseBackendTimeout, err.Error())
		return nil, err
	}
	return st, nil
}

func (s *Session) allocateID() (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.streams) >= s.maxStreams {
		return 0, errors.New("mux: max concurrent streams exceeded")
	}
	now := time.Now()
	for id, until := range s.quarantined {
		if !now.Before(until) {
			delete(s.quarantined, id)
		}
	}
	for attempts := 0; attempts < 65536; attempts++ {
		s.nextID++
		if s.nextID == ControlConnID {
			s.nextID = 1
		}
		candidate := s.nextID
		if _, inUse := s.streams[candidate]; inUse {
			continue
		}
		if until, q := s.quarantined[candidate]; q && now.Before(until) {
			continue
		}
		return candidate, nil
	}
	return 0, errors.New("mux: exhausted conn_id space")
}

func (s *Session) releaseStream(id uint32) {
	s.releaseStreamMode(id, false)
}

func (s *Session) releaseStreamGraceful(id uint32) {
	s.releaseStreamMode(id, true)
}

func (s *Session) releaseStreamMode(id uint32, graceful bool) {
	s.mu.Lock()
	_, existed := s.streams[id]
	if existed {
		delete(s.streams, id)
		s.quarantined[id] = time.Now().Add(s.quarantine)
	}
	s.mu.Unlock()
	if existed {
		s.activeStreams.Add(-1)
		if graceful {
			s.sched.DrainAndRemoveStream(id)
		} else {
			s.sched.RemoveStream(id)
		}
	}
}

func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.cancel()
		s.sched.Stop()
		_ = s.conn.Close()

		s.mu.Lock()
		all := make([]*Stream, 0, len(s.streams))
		for _, st := range s.streams {
			all = append(all, st)
		}
		s.streams = make(map[uint32]*Stream)
		s.mu.Unlock()

		for _, st := range all {
			st.markRemoteClose(CloseUpstreamFailure, "tunnel closed")
		}
	})
}

func (s *Session) writeLoop() {
	pingTicker := time.NewTicker(s.pingInterval)
	defer pingTicker.Stop()

	go func() {
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-pingTicker.C:
				_ = s.sched.EnqueueControl(Frame{Type: FramePing, ConnID: ControlConnID})
			}
		}
	}()

	for {
		f, ok := s.sched.WaitFrame(s.ctx)
		if !ok {
			return
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
		if err := s.conn.WriteMessage(websocket.BinaryMessage, EncodeFrame(f)); err != nil {
			s.Close()
			return
		}
	}
}

func (s *Session) readLoop() {
	s.conn.SetReadLimit(int64(HeaderBytes + MaxFramePayload))
	_ = s.conn.SetReadDeadline(time.Now().Add(s.pongTimeout))
	s.conn.SetPongHandler(func(string) error {
		_ = s.conn.SetReadDeadline(time.Now().Add(s.pongTimeout))
		return nil
	})

	for {
		msgType, raw, err := s.conn.ReadMessage()
		if err != nil {
			s.Close()
			return
		}
		_ = s.conn.SetReadDeadline(time.Now().Add(s.pongTimeout))
		if msgType != websocket.BinaryMessage {
			continue
		}
		f, err := DecodeFrame(raw)
		if err != nil {
			s.logger.Warn("mux decode error", "error", err)
			s.Close()
			return
		}
		s.dispatchFrame(f)
	}
}

func (s *Session) dispatchFrame(f Frame) {
	if f.ConnID == ControlConnID {
		switch f.Type {
		case FramePing:
			_ = s.sched.EnqueueControl(Frame{Type: FramePong, ConnID: ControlConnID})
		case FramePong:
			// read deadline already refreshed
		case FramePorts:
			var payload PortsPayload
			if err := json.Unmarshal(f.Payload, &payload); err == nil {
				s.mu.Lock()
				s.ports = append([]DetectedPort(nil), payload.Ports...)
				s.mu.Unlock()
				if s.onPorts != nil {
					s.onPorts(payload.Ports)
				}
			}
		}
		return
	}

	switch f.Type {
	case FrameOpen:
		s.handleOpen(f)
	case FrameOpenAck:
		if st := s.lookupStream(f.ConnID); st != nil {
			st.markOpenAck()
		}
	case FrameData:
		if st := s.lookupStream(f.ConnID); st != nil {
			st.pushInbound(f.Payload)
		}
	case FrameShutdown:
		if st := s.lookupStream(f.ConnID); st != nil {
			st.markRemoteShutdown()
		}
	case FrameClose:
		reason, detail := DecodeClosePayload(f.Payload)
		if st := s.lookupStream(f.ConnID); st != nil {
			st.markRemoteClose(reason, detail)
		}
	case FramePause:
		s.sched.SetRemotePaused(f.ConnID, true)
	case FrameResume:
		s.sched.SetRemotePaused(f.ConnID, false)
	}
}

func (s *Session) lookupStream(id uint32) *Stream {
	s.mu.RLock()
	st := s.streams[id]
	s.mu.RUnlock()
	return st
}

func (s *Session) handleOpen(f Frame) {
	if s.accept == nil {
		_ = s.sched.EnqueueControl(Frame{
			Type:    FrameClose,
			ConnID:  f.ConnID,
			Payload: EncodeClosePayload(CloseRouteForbidden, "peer does not accept inbound streams"),
		})
		return
	}
	var req OpenRequest
	if err := json.Unmarshal(f.Payload, &req); err != nil {
		_ = s.sched.EnqueueControl(Frame{
			Type:    FrameClose,
			ConnID:  f.ConnID,
			Payload: EncodeClosePayload(CloseRouteForbidden, fmt.Sprintf("invalid open request: %v", err)),
		})
		return
	}

	s.mu.Lock()
	if len(s.streams) >= s.maxStreams {
		s.mu.Unlock()
		_ = s.sched.EnqueueControl(Frame{
			Type:    FrameClose,
			ConnID:  f.ConnID,
			Payload: EncodeClosePayload(CloseQuotaExceeded, "max streams exceeded"),
		})
		return
	}
	if _, exists := s.streams[f.ConnID]; exists {
		s.mu.Unlock()
		return
	}
	st := newStream(f.ConnID, s, req.Target, true)
	s.streams[f.ConnID] = st
	s.mu.Unlock()
	s.activeStreams.Add(1)
	s.sched.RegisterStream(f.ConnID)

	go func() {
		reason, err := s.accept(s.ctx, st, req)
		if err != nil {
			if reason == CloseNormal {
				reason = CloseBackendRefused
			}
			st.CloseWithReason(reason, err.Error())
		}
	}()
}

// SendOpenAck signals to the initiator that the local backend connection succeeded.
func (s *Session) SendOpenAck(connID uint32) error {
	return s.sched.EnqueueControl(Frame{Type: FrameOpenAck, ConnID: connID})
}
