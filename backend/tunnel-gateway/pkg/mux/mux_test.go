package mux

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestSchedulerFairnessAndControlPriority(t *testing.T) {
	sched := NewScheduler(SchedulerOptions{
		QueueCap: 16,
		Quantum:  2,
		Budget:   1 << 20,
	})
	sched.RegisterStream(1)
	sched.RegisterStream(2)

	// Queue 6 chunks on stream 1 (bulk download) and 2 chunks on stream 2 (API request).
	for i := 0; i < 6; i++ {
		if err := sched.EnqueueData(context.Background(), 1, []byte("bulk")); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := sched.EnqueueData(context.Background(), 2, []byte("api!")); err != nil {
			t.Fatal(err)
		}
	}
	// Enqueue a control frame AFTER data frames: must be dequeued FIRST.
	if err := sched.EnqueueControl(Frame{Type: FrameOpen, ConnID: 3}); err != nil {
		t.Fatal(err)
	}
	if err := sched.EnqueueShutdown(2); err != nil {
		t.Fatal(err)
	}

	var order []string
	for {
		f, ok := sched.NextFrame()
		if !ok {
			break
		}
		order = append(order, f.Type.String()+":"+string('0'+byte(f.ConnID)))
	}

	if len(order) != 10 {
		t.Fatalf("expected 10 frames, got %d: %v", len(order), order)
	}
	// Control frame first, then quantum=2 of stream 1, then quantum=2 of stream 2, then SHUTDOWN of stream 2 BEFORE remaining bulk stream 1 frames!
	if order[0] != "OPEN:3" {
		t.Fatalf("control frame must precede data, got %v", order)
	}
	if order[1] != "DATA:1" || order[2] != "DATA:1" || order[3] != "DATA:2" || order[4] != "DATA:2" {
		t.Fatalf("expected WRR quantum=2 interleaving, got %v", order)
	}
	if order[5] != "SHUTDOWN:2" {
		t.Fatalf("expected drained stream 2 SHUTDOWN ahead of remaining bulk stream 1 frames, got %v", order)
	}
}

func TestSessionBidirectionalHalfCloseAndPorts(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srvReady := make(chan *Session, 1)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		sess := NewSession(r.Context(), conn, SessionOptions{
			PingInterval: 5 * time.Second,
			PongTimeout:  15 * time.Second,
		})
		sess.Start()
		srvReady <- sess
		sess.Wait()
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}

	var clientSess *Session
	clientSess = NewSession(context.Background(), clientConn, SessionOptions{
		PingInterval: 5 * time.Second,
		PongTimeout:  15 * time.Second,
		Accept: func(_ context.Context, st *Stream, req OpenRequest) (CloseReason, error) {
			if req.Target == "forbidden:8900" {
				return CloseRouteForbidden, io.ErrClosedPipe
			}
			_ = clientSess.SendOpenAck(st.ID())
			// Read entire upload until client CloseWrite(), then echo back + CloseWrite().
			go func() {
				body, _ := io.ReadAll(st)
				_, _ = st.Write(append([]byte("echo:"), body...))
				_ = st.CloseWrite()
			}()
			return CloseNormal, nil
		},
	})
	clientSess.Start()
	defer clientSess.Close()

	srvSess := <-srvReady
	defer srvSess.Close()

	// 1. Report ports from agent -> gateway
	if err := clientSess.SendPorts([]DetectedPort{{Port: 8899, Protocol: "http"}}); err != nil {
		t.Fatalf("SendPorts: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(srvSess.Ports()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := srvSess.Ports(); len(got) != 1 || got[0].Port != 8899 {
		t.Fatalf("unexpected reported ports: %+v", got)
	}

	// 2. Concurrent half-close streams with 128 KiB payloads.
	payload := bytes.Repeat([]byte("A"), 128*1024)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := srvSess.OpenStream(context.Background(), OpenRequest{Target: "127.0.0.1:8899"}, nil)
			if err != nil {
				t.Errorf("OpenStream: %v", err)
				return
			}
			defer st.Close()
			if _, err := st.Write(payload); err != nil {
				t.Errorf("Write: %v", err)
				return
			}
			if err := st.CloseWrite(); err != nil {
				t.Errorf("CloseWrite: %v", err)
				return
			}
			resp, err := io.ReadAll(st)
			if err != nil {
				t.Errorf("ReadAll: %v", err)
				return
			}
			want := append([]byte("echo:"), payload...)
			if !bytes.Equal(resp, want) {
				t.Errorf("echo mismatch: got %d bytes, want %d", len(resp), len(want))
			}
		}()
	}
	wg.Wait()

	// 3. Forbidden target fails immediately with close error.
	if _, err := srvSess.OpenStream(context.Background(), OpenRequest{Target: "forbidden:8900"}, nil); err == nil {
		t.Fatalf("expected forbidden target to fail OpenStream")
	}
}
