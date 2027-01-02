package agentserver

import (
	"context"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type EdgeWSSession struct {
	conn           *websocket.Conn
	writeMu        sync.Mutex
	dataWriteState WebsocketDataWriteState
	Sched          *EdgeScheduler `json:"-" yaml:"-"`
	Closed         chan struct{}  `json:"-" yaml:"-"`
	closeOnce      sync.Once
}

func NewEdgeWSSession(conn *websocket.Conn) *EdgeWSSession {
	conn.SetReadLimit(MaxWebSocketMessageBytes())
	session := &EdgeWSSession{
		conn:   conn,
		Sched:  NewEdgeScheduler(EdgeSchedulerOptions{}),
		Closed: make(chan struct{}),
	}
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(EdgeWSReadTimeout()))
		return nil
	})
	return session
}

func (s *EdgeWSSession) Close() {
	s.closeOnce.Do(func() {
		s.Sched.Stop()
		_ = s.conn.Close()
		close(s.Closed)
	})
}

func (s *EdgeWSSession) Writer(ctx context.Context) {
	for {
		frame, ok := s.Sched.WaitFrame(ctx)
		if !ok {
			return
		}
		encoded, err := frame.encode()
		if err != nil {
			s.Close()
			return
		}
		if err := writeWebSocketBinary(s.conn, &s.writeMu, &s.dataWriteState, encoded, AgentWSDataWriteTimeout); err != nil {
			s.Close()
			return
		}
	}
}

func (s *EdgeWSSession) PingLoop(ctx context.Context) {
	ticker := time.NewTicker(agentWSPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.Closed:
			return
		case <-ticker.C:
			if !WriteHeartbeatPing(s.conn, &s.dataWriteState, []byte("edge"), agentWSPingWriteTimeout) {
				s.Close()
				return
			}
		}
	}
}

func (s *EdgeWSSession) ReadLoop(onFrame func(EdgeFrame) error) {
	_ = s.conn.SetReadDeadline(time.Now().Add(EdgeWSReadTimeout()))
	for {
		messageType, payload, err := ReadWebSocketMessage(s.conn, func() {
			_ = s.conn.SetReadDeadline(time.Now().Add(EdgeWSReadTimeout()))
		})
		if err != nil {
			s.Close()
			return
		}
		if messageType != websocket.BinaryMessage {
			continue
		}
		frame, err := decodeEdgeFrame(payload)
		if err != nil {
			s.Close()
			return
		}
		if err := onFrame(frame); err != nil {
			s.Close()
			return
		}
	}
}
