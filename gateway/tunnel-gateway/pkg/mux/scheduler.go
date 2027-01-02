package mux

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	DefaultQueueCap    = 16
	DefaultQuantum     = 2
	DefaultMemBudget   = 64 << 20 // 64 MiB default per-session budget (configurable up to 512 MiB)
	DefaultWriteStall  = 30 * time.Second
	DefaultQuarantine  = 30 * time.Second
	pauseHighWatermark = 0.75
	pauseLowWatermark  = 0.40
)

var (
	ErrSessionClosed = errors.New("mux: session closed")
	ErrStreamClosed  = errors.New("mux: stream closed")
	ErrWriteStalled  = errors.New("mux: write queue stalled")
)

type schedStream struct {
	id            uint32
	queue         []Frame
	queuedBytes   int64
	inReady       bool
	shutdownWant  bool
	inFinQ        bool
	removeOnDrain bool
	remotePaused  bool
	closed        bool
}

// Scheduler implements the single-writer weighted round-robin (WRR) fair queue
// with control-frame priority, half-close ordering (finQ), and byte-budget
// backpressure inspired by doops-edge.
//
// Dequeue order:
//  1. Priority control frames (OPEN / OPEN_ACK / CLOSE / PAUSE / RESUME / PORTS / PING / PONG)
//  2. Drained half-close SHUTDOWN frames (finQ — never overtakes its own DATA, never blocked behind another stream's bulk transfer)
//  3. DATA frames round-robin across ready streams with per-turn quantum limit
type Scheduler struct {
	mu           sync.Mutex
	streams      map[uint32]*schedStream
	control      []Frame
	finQ         []uint32
	ready        []uint32
	current      uint32
	quantumLeft  int
	quantum      int
	queueCap     int
	budgetLimit  int64
	budgetUsed   int64
	pausedByMe   map[uint32]bool
	fullSince    time.Time
	stallAfter   time.Duration
	stopped      bool
	notify       chan struct{}
	space        chan struct{}
	onPauseDelta func(connID uint32, pause bool)
}

type SchedulerOptions struct {
	QueueCap   int
	Quantum    int
	Budget     int64
	StallAfter time.Duration
}

func NewScheduler(opts SchedulerOptions) *Scheduler {
	qCap := opts.QueueCap
	if qCap <= 0 {
		qCap = DefaultQueueCap
	}
	quantum := opts.Quantum
	if quantum <= 0 {
		quantum = DefaultQuantum
	}
	budget := opts.Budget
	if budget <= 0 {
		budget = DefaultMemBudget
	}
	stall := opts.StallAfter
	if stall <= 0 {
		stall = DefaultWriteStall
	}
	return &Scheduler{
		streams:     make(map[uint32]*schedStream),
		quantum:     quantum,
		queueCap:    qCap,
		budgetLimit: budget,
		pausedByMe:  make(map[uint32]bool),
		stallAfter:  stall,
		notify:      make(chan struct{}, 1),
		space:       make(chan struct{}, 1),
	}
}

func kick(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Scheduler) RegisterStream(id uint32) {
	s.mu.Lock()
	if _, exists := s.streams[id]; !exists {
		s.streams[id] = &schedStream{id: id}
	}
	s.mu.Unlock()
}

func (s *Scheduler) RemoveStream(id uint32) {
	s.mu.Lock()
	if st, ok := s.streams[id]; ok {
		st.closed = true
		s.budgetUsed -= st.queuedBytes
		if s.budgetUsed < 0 {
			s.budgetUsed = 0
		}
		st.queue = nil
		st.queuedBytes = 0
		delete(s.streams, id)
		delete(s.pausedByMe, id)
		if s.current == id {
			s.current = 0
			s.quantumLeft = 0
		}
		s.maybeReleaseFullLocked()
		kick(s.space)
	}
	s.mu.Unlock()
}

// DrainAndRemoveStream marks a stream for removal once all queued DATA and any
// pending SHUTDOWN frame have been emitted. Used on graceful bidirectional half-close.
func (s *Scheduler) DrainAndRemoveStream(id uint32) {
	s.mu.Lock()
	if st, ok := s.streams[id]; ok {
		if len(st.queue) == 0 && !st.shutdownWant {
			st.closed = true
			delete(s.streams, id)
			delete(s.pausedByMe, id)
			if s.current == id {
				s.current = 0
				s.quantumLeft = 0
			}
		} else {
			st.removeOnDrain = true
		}
	}
	s.mu.Unlock()
}

func (s *Scheduler) SetRemotePaused(id uint32, paused bool) {
	s.mu.Lock()
	if st, ok := s.streams[id]; ok && !st.closed {
		wasPaused := st.remotePaused
		st.remotePaused = paused
		if wasPaused && !paused && len(st.queue) > 0 && !st.inReady {
			st.inReady = true
			s.ready = append(s.ready, id)
			kick(s.notify)
		}
	}
	s.mu.Unlock()
}

func (s *Scheduler) EnqueueControl(f Frame) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	s.control = append(s.control, f)
	s.mu.Unlock()
	kick(s.notify)
	return nil
}

// EnqueueData queues a DATA frame for stream id, blocking when either the
// stream's per-conn queue or the session's byte budget is saturated.
func (s *Scheduler) EnqueueData(ctx context.Context, id uint32, chunk []byte) error {
	payload := make([]byte, len(chunk))
	copy(payload, chunk)
	size := int64(len(payload))
	if size == 0 {
		return nil
	}

	for {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return ErrSessionClosed
		}
		st, ok := s.streams[id]
		if !ok || st.closed {
			s.mu.Unlock()
			return ErrStreamClosed
		}
		hasQueue := len(st.queue) < s.queueCap
		hasBudget := s.budgetUsed+size <= s.budgetLimit || (s.budgetUsed == 0 && size > s.budgetLimit)
		if hasQueue && hasBudget {
			st.queue = append(st.queue, Frame{Type: FrameData, ConnID: id, Payload: payload})
			st.queuedBytes += size
			s.budgetUsed += size
			if !st.remotePaused && !st.inReady && s.current != id {
				st.inReady = true
				s.ready = append(s.ready, id)
			}
			s.checkWatermarkLocked()
			s.mu.Unlock()
			kick(s.notify)
			return nil
		}
		if !hasBudget && s.fullSince.IsZero() {
			s.fullSince = time.Now()
		}
		if !s.fullSince.IsZero() && time.Since(s.fullSince) >= s.stallAfter {
			s.mu.Unlock()
			return ErrWriteStalled
		}
		spaceCh := s.space
		s.mu.Unlock()

		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-spaceCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// EnqueueShutdown schedules a half-close SHUTDOWN frame strictly after any
// already-queued DATA frames for stream id.
func (s *Scheduler) EnqueueShutdown(id uint32) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	st, ok := s.streams[id]
	if !ok || st.closed {
		s.mu.Unlock()
		return ErrStreamClosed
	}
	if !st.shutdownWant {
		st.shutdownWant = true
		if len(st.queue) == 0 && !st.inFinQ {
			st.inFinQ = true
			s.finQ = append(s.finQ, id)
		}
	}
	s.mu.Unlock()
	kick(s.notify)
	return nil
}

func (s *Scheduler) BudgetUsed() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.budgetUsed
}

func (s *Scheduler) Stop() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	kick(s.notify)
	kick(s.space)
}

func (s *Scheduler) WaitFrame(ctx context.Context) (Frame, bool) {
	for {
		if f, ok := s.NextFrame(); ok {
			return f, true
		}
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return Frame{}, false
		}
		notifyCh := s.notify
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return Frame{}, false
		case <-notifyCh:
		}
	}
}

func (s *Scheduler) NextFrame() (Frame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return Frame{}, false
	}

	// 1. Control frames always go first.
	if len(s.control) > 0 {
		f := s.control[0]
		s.control = s.control[1:]
		return f, true
	}

	// 2. Drained SHUTDOWN frames go next (preserve per-stream order without blocking behind bulk streams).
	for len(s.finQ) > 0 {
		id := s.finQ[0]
		s.finQ = s.finQ[1:]
		st, ok := s.streams[id]
		if !ok || st.closed {
			continue
		}
		st.inFinQ = false
		if st.shutdownWant && len(st.queue) == 0 {
			st.shutdownWant = false
			if st.removeOnDrain {
				st.closed = true
				delete(s.streams, id)
				delete(s.pausedByMe, id)
				if s.current == id {
					s.current = 0
					s.quantumLeft = 0
				}
			}
			return Frame{Type: FrameShutdown, ConnID: id}, true
		}
	}

	// 3. Weighted Round-Robin DATA dequeue.
	for {
		if s.current == 0 || s.quantumLeft <= 0 {
			if s.current != 0 {
				if prev, ok := s.streams[s.current]; ok && !prev.closed && !prev.remotePaused && len(prev.queue) > 0 && !prev.inReady {
					prev.inReady = true
					s.ready = append(s.ready, prev.id)
				}
				s.current = 0
				s.quantumLeft = 0
			}
			if len(s.ready) == 0 {
				return Frame{}, false
			}
			nextID := s.ready[0]
			s.ready = s.ready[1:]
			st, ok := s.streams[nextID]
			if !ok || st.closed {
				continue
			}
			st.inReady = false
			if st.remotePaused || len(st.queue) == 0 {
				continue
			}
			s.current = nextID
			s.quantumLeft = s.quantum
		}

		st, ok := s.streams[s.current]
		if !ok || st.closed || st.remotePaused || len(st.queue) == 0 {
			s.current = 0
			s.quantumLeft = 0
			continue
		}

		f := st.queue[0]
		st.queue = st.queue[1:]
		size := int64(len(f.Payload))
		st.queuedBytes -= size
		if st.queuedBytes < 0 {
			st.queuedBytes = 0
		}
		s.budgetUsed -= size
		if s.budgetUsed < 0 {
			s.budgetUsed = 0
		}
		s.quantumLeft--

		if len(st.queue) == 0 {
			if st.shutdownWant && !st.inFinQ {
				st.inFinQ = true
				s.finQ = append(s.finQ, st.id)
			} else if !st.shutdownWant && st.removeOnDrain {
				st.closed = true
				delete(s.streams, st.id)
				delete(s.pausedByMe, st.id)
			}
			s.current = 0
			s.quantumLeft = 0
		}

		s.maybeReleaseFullLocked()
		s.checkWatermarkLocked()
		kick(s.space)
		return f, true
	}
}

func (s *Scheduler) maybeReleaseFullLocked() {
	if s.budgetUsed < s.budgetLimit {
		s.fullSince = time.Time{}
	}
}

func (s *Scheduler) checkWatermarkLocked() {
	if s.budgetLimit <= 0 {
		return
	}
	ratio := float64(s.budgetUsed) / float64(s.budgetLimit)
	if ratio >= pauseHighWatermark {
		// Pause heaviest queued streams to relieve pressure.
		var heaviest uint32
		var maxBytes int64
		for id, st := range s.streams {
			if !st.closed && !s.pausedByMe[id] && st.queuedBytes > maxBytes {
				heaviest = id
				maxBytes = st.queuedBytes
			}
		}
		if heaviest != 0 {
			s.pausedByMe[heaviest] = true
			if s.onPauseDelta != nil {
				s.onPauseDelta(heaviest, true)
			}
		}
	} else if ratio <= pauseLowWatermark && len(s.pausedByMe) > 0 {
		for id := range s.pausedByMe {
			delete(s.pausedByMe, id)
			if s.onPauseDelta != nil {
				s.onPauseDelta(id, false)
			}
		}
	}
}
