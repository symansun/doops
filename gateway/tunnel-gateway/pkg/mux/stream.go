package mux

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	streamReadBufferCap = 512 << 10 // 512 KiB per-stream inbound buffer before PAUSE
	streamReadLowMark   = 128 << 10 // 128 KiB resume watermark
)

type streamAddr string

func (a streamAddr) Network() string { return "tunnel-mux" }
func (a streamAddr) String() string  { return string(a) }

// Stream implements net.Conn plus CloseWrite() over a single multiplexed conn_id.
// Both L4 TLS-passthrough splices and Go's stdlib httputil.ReverseProxy DialContext
// operate directly on *Stream with full HTTP/1.1, SSE, and WebSocket support.
type Stream struct {
	id         uint32
	session    *Session
	localAddr  streamAddr
	remoteAddr streamAddr

	mu            sync.Mutex
	cond          *sync.Cond
	buf           []byte
	readEOF       bool
	writeClosed   bool
	closed        bool
	closeErr      error
	pausedPeer    bool
	openAcked     bool
	openAckCh     chan error
	readDeadline  time.Time
	writeDeadline time.Time
}

func newStream(id uint32, s *Session, remote string, openAcked bool) *Stream {
	st := &Stream{
		id:         id,
		session:    s,
		localAddr:  streamAddr("mux-local"),
		remoteAddr: streamAddr(remote),
		openAcked:  openAcked,
		openAckCh:  make(chan error, 1),
	}
	st.cond = sync.NewCond(&st.mu)
	if openAcked {
		close(st.openAckCh)
	}
	return st
}

func (st *Stream) ID() uint32 { return st.id }

func (st *Stream) waitOpenAck(ctx context.Context) error {
	select {
	case err, ok := <-st.openAckCh:
		if !ok {
			return nil
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (st *Stream) markOpenAck() {
	st.mu.Lock()
	if !st.openAcked {
		st.openAcked = true
		close(st.openAckCh)
	}
	st.mu.Unlock()
}

func (st *Stream) pushInbound(data []byte) {
	if len(data) == 0 {
		return
	}
	var sendPause bool
	st.mu.Lock()
	if st.closed || st.readEOF {
		st.mu.Unlock()
		return
	}
	st.buf = append(st.buf, data...)
	if !st.pausedPeer && len(st.buf) >= streamReadBufferCap {
		st.pausedPeer = true
		sendPause = true
	}
	st.cond.Broadcast()
	st.mu.Unlock()

	if sendPause {
		_ = st.session.sched.EnqueueControl(Frame{Type: FramePause, ConnID: st.id})
	}
}

func (st *Stream) markRemoteShutdown() {
	var bothDone bool
	st.mu.Lock()
	st.readEOF = true
	if st.writeClosed {
		st.closed = true
		bothDone = true
	}
	st.cond.Broadcast()
	st.mu.Unlock()
	if bothDone {
		st.session.releaseStreamGraceful(st.id)
	}
}

func (st *Stream) markRemoteClose(reason CloseReason, detail string) {
	err := io.EOF
	if reason != CloseNormal {
		if detail != "" {
			err = errors.New("tunnel stream closed (" + reason.String() + "): " + detail)
		} else {
			err = errors.New("tunnel stream closed (" + reason.String() + ")")
		}
	}
	st.mu.Lock()
	if !st.openAcked {
		st.openAcked = true
		st.openAckCh <- err
		close(st.openAckCh)
	}
	st.readEOF = true
	st.writeClosed = true
	st.closed = true
	if st.closeErr == nil {
		st.closeErr = err
	}
	st.cond.Broadcast()
	st.mu.Unlock()
	st.session.releaseStream(st.id)
}

func (st *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	st.mu.Lock()
	for len(st.buf) == 0 {
		if st.readEOF {
			err := st.closeErr
			if err == nil {
				err = io.EOF
			}
			st.mu.Unlock()
			return 0, err
		}
		if !st.readDeadline.IsZero() && !time.Now().Before(st.readDeadline) {
			st.mu.Unlock()
			return 0, osTimeoutError{}
		}
		if !st.readDeadline.IsZero() {
			waitDur := time.Until(st.readDeadline)
			timer := time.AfterFunc(waitDur, func() {
				st.mu.Lock()
				st.cond.Broadcast()
				st.mu.Unlock()
			})
			st.cond.Wait()
			timer.Stop()
		} else {
			st.cond.Wait()
		}
	}
	n := copy(p, st.buf)
	if n == len(st.buf) {
		st.buf = st.buf[:0]
	} else {
		st.buf = append(st.buf[:0], st.buf[n:]...)
	}
	var sendResume bool
	if st.pausedPeer && len(st.buf) <= streamReadLowMark {
		st.pausedPeer = false
		sendResume = true
	}
	st.mu.Unlock()

	if sendResume {
		_ = st.session.sched.EnqueueControl(Frame{Type: FrameResume, ConnID: st.id})
	}
	return n, nil
}

func (st *Stream) Write(p []byte) (int, error) {
	st.mu.Lock()
	if st.closed || st.writeClosed {
		st.mu.Unlock()
		return 0, net.ErrClosed
	}
	dl := st.writeDeadline
	st.mu.Unlock()

	ctx := st.session.ctx
	var cancel context.CancelFunc
	if !dl.IsZero() {
		if !time.Now().Before(dl) {
			return 0, osTimeoutError{}
		}
		ctx, cancel = context.WithDeadline(ctx, dl)
		defer cancel()
	}

	written := 0
	for len(p) > 0 {
		chunkSize := len(p)
		if chunkSize > st.session.maxChunk {
			chunkSize = st.session.maxChunk
		}
		if err := st.session.sched.EnqueueData(ctx, st.id, p[:chunkSize]); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return written, osTimeoutError{}
			}
			return written, err
		}
		written += chunkSize
		p = p[chunkSize:]
	}
	return written, nil
}

// CloseWrite half-closes the outbound write direction (sends SHUTDOWN after queued DATA).
func (st *Stream) CloseWrite() error {
	var bothDone bool
	st.mu.Lock()
	if st.closed || st.writeClosed {
		st.mu.Unlock()
		return nil
	}
	st.writeClosed = true
	if st.readEOF {
		st.closed = true
		bothDone = true
	}
	st.mu.Unlock()

	_ = st.session.sched.EnqueueShutdown(st.id)
	if bothDone {
		st.session.releaseStreamGraceful(st.id)
	}
	return nil
}

func (st *Stream) Close() error {
	st.CloseWithReason(CloseNormal, "")
	return nil
}

func (st *Stream) CloseWithReason(reason CloseReason, detail string) {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	st.closed = true
	st.readEOF = true
	st.writeClosed = true
	if st.closeErr == nil {
		st.closeErr = net.ErrClosed
	}
	if !st.openAcked {
		st.openAcked = true
		st.openAckCh <- net.ErrClosed
		close(st.openAckCh)
	}
	st.cond.Broadcast()
	st.mu.Unlock()

	_ = st.session.sched.EnqueueControl(Frame{
		Type:    FrameClose,
		ConnID:  st.id,
		Payload: EncodeClosePayload(reason, detail),
	})
	st.session.releaseStream(st.id)
}

func (st *Stream) LocalAddr() net.Addr  { return st.localAddr }
func (st *Stream) RemoteAddr() net.Addr { return st.remoteAddr }

func (st *Stream) SetDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	st.writeDeadline = t
	st.cond.Broadcast()
	st.mu.Unlock()
	return nil
}

func (st *Stream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	st.cond.Broadcast()
	st.mu.Unlock()
	return nil
}

func (st *Stream) SetWriteDeadline(t time.Time) error {
	st.mu.Lock()
	st.writeDeadline = t
	st.mu.Unlock()
	return nil
}

type osTimeoutError struct{}

func (osTimeoutError) Error() string   { return "i/o timeout" }
func (osTimeoutError) Timeout() bool   { return true }
func (osTimeoutError) Temporary() bool { return true }
