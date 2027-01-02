package agentserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHKeepAliveModeResolution(t *testing.T) {
	cases := []struct {
		env  string
		want sshKeepAliveMode
	}{
		{"", sshKeepAliveTCP},
		{"tcp", sshKeepAliveTCP},
		{"TCP", sshKeepAliveTCP},
		{"  tcp  ", sshKeepAliveTCP},
		{"off", sshKeepAliveOff},
		{"OFF", sshKeepAliveOff},
		{"0", sshKeepAliveOff},
		{"false", sshKeepAliveOff},
		{"none", sshKeepAliveOff},
		{"ssh", sshKeepAliveSSH},
		{"SSH", sshKeepAliveSSH},
		{"unexpected-value", sshKeepAliveTCP},
	}
	for _, tc := range cases {
		got := resolveSSHKeepAliveMode(func(key string) string {
			if key == "DOOPS_SSH_KEEPALIVE" {
				return tc.env
			}
			return ""
		})
		if got != tc.want {
			t.Fatalf("DOOPS_SSH_KEEPALIVE=%q: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestSSHKeepAliveDialerConfig(t *testing.T) {
	dOff := newSSHNetDialer(5*time.Second, sshKeepAliveOff)
	if dOff.KeepAlive >= 0 || dOff.KeepAliveConfig.Enable {
		t.Fatalf("expected keepalive disabled for off mode: %+v", dOff)
	}
	for _, mode := range []sshKeepAliveMode{sshKeepAliveTCP, sshKeepAliveSSH} {
		d := newSSHNetDialer(5*time.Second, mode)
		if d.KeepAlive != 20*time.Second || !d.KeepAliveConfig.Enable ||
			d.KeepAliveConfig.Idle != 20*time.Second ||
			d.KeepAliveConfig.Interval != 10*time.Second ||
			d.KeepAliveConfig.Count != 3 {
			t.Fatalf("unexpected TCP keepalive config for mode %q: %+v", mode, d.KeepAliveConfig)
		}
	}
}

type fakeKeepAliveClient struct {
	sendFn func(name string, wantReply bool, payload []byte) (bool, []byte, error)
	closed chan struct{}
	once   sync.Once
}

func newFakeKeepAliveClient(sendFn func(string, bool, []byte) (bool, []byte, error)) *fakeKeepAliveClient {
	return &fakeKeepAliveClient{
		sendFn: sendFn,
		closed: make(chan struct{}),
	}
}

func (f *fakeKeepAliveClient) SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error) {
	return f.sendFn(name, wantReply, payload)
}

func (f *fakeKeepAliveClient) Wait() error {
	<-f.closed
	return io.EOF
}

func (f *fakeKeepAliveClient) Close() {
	f.once.Do(func() { close(f.closed) })
}

func TestSSHKeepAliveSingleFlightPreventsStackedRequests(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var totalCalls atomic.Int32
	releaseFirst := make(chan struct{})

	client := newFakeKeepAliveClient(func(name string, wantReply bool, _ []byte) (bool, []byte, error) {
		if name != "keepalive@openssh.com" || !wantReply {
			t.Errorf("unexpected keepalive request: name=%q wantReply=%v", name, wantReply)
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		n := totalCalls.Add(1)
		if n == 1 {
			<-releaseFirst
		}
		inFlight.Add(-1)
		return true, nil, nil
	})
	defer client.Close()

	ka := startSSHKeepAlive(client, sshKeepAliveOptions{
		Interval:         15 * time.Millisecond,
		Timeout:          2 * time.Second,
		SkipInitialProbe: true,
	})
	defer func() {
		ka.Stop()
		<-ka.Done()
	}()

	// Wait until multiple ticks have fired while the first SendRequest is still blocked.
	deadline := time.Now().Add(2 * time.Second)
	for ka.SkipCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ka.SkipCount() < 2 {
		t.Fatalf("expected single-flight CAS guard to skip overlapping ticks, skipCount=%d", ka.SkipCount())
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("expected max concurrent SendRequest = 1, got %d", got)
	}
	close(releaseFirst)

	// Confirm subsequent ping succeeds once first completes and loop stays healthy.
	deadline = time.Now().Add(2 * time.Second)
	for totalCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if totalCalls.Load() < 2 {
		t.Fatalf("expected second keepalive ping after first released, total=%d", totalCalls.Load())
	}
	if ka.Degraded() {
		t.Fatal("keepalive must not degrade when slow request completes within timeout")
	}
}

func TestSSHKeepAliveGracefulDegradationPostSettle(t *testing.T) {
	var calls atomic.Int32
	var degradedReason atomic.Value

	client := newFakeKeepAliveClient(func(_ string, _ bool, _ []byte) (bool, []byte, error) {
		if calls.Add(1) == 1 {
			return true, nil, nil // initial settle probe succeeds
		}
		return false, nil, errors.New("keepalive rejected")
	})
	defer client.Close()

	ka := startSSHKeepAlive(client, sshKeepAliveOptions{
		Interval:               15 * time.Millisecond,
		Timeout:                200 * time.Millisecond,
		SettleDelay:            5 * time.Millisecond,
		MaxConsecutiveFailures: 3,
		OnDegraded: func(reason string) {
			degradedReason.Store(reason)
		},
	})

	select {
	case <-ka.Done():
	case <-time.After(2 * time.Second):
		ka.Stop()
		t.Fatal("timed out waiting for graceful degradation")
	}
	if !ka.Degraded() {
		t.Fatal("expected keepalive handle to be marked degraded")
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("expected 1 settle + 3 failed pings = 4 calls, got %d", got)
	}
	if reason, _ := degradedReason.Load().(string); reason != "consecutive_keepalive_failures" {
		t.Fatalf("unexpected degraded reason: %q", reason)
	}
}

func startKeepAliveTestSSHServer(t *testing.T, acceptKeepAlive bool) (int, *atomic.Int32) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var keepAliveSeen atomic.Int32
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sconn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				go func() {
					for req := range reqs {
						if req.Type == "keepalive@openssh.com" {
							keepAliveSeen.Add(1)
							if req.WantReply {
								_ = req.Reply(acceptKeepAlive, nil)
							}
							continue
						}
						if req.WantReply {
							_ = req.Reply(false, nil)
						}
					}
				}()
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, creqs, err := newCh.Accept()
					if err != nil {
						return
					}
					go func(ch ssh.Channel, creqs <-chan *ssh.Request) {
						defer ch.Close()
						for r := range creqs {
							if r.Type == "exec" {
								_ = r.Reply(true, nil)
								_, _ = io.WriteString(ch, "alive-ok\n")
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								return
							}
							if r.WantReply {
								_ = r.Reply(false, nil)
							}
						}
					}(ch, creqs)
				}
			}(raw)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, &keepAliveSeen
}

func TestSSHKeepAliveLiveGracefulDegradationKeepsSessionAlive(t *testing.T) {
	port, seen := startKeepAliveTestSSHServer(t, false)
	t.Setenv("DOOPS_SSH_KEEPALIVE", "tcp")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := DialSSH(ctx, SshDialSpec{
		Host:          "127.0.0.1",
		Port:          port,
		Username:      "ops",
		StrictHostKey: "no",
	})
	if err != nil {
		t.Fatalf("dialSSH failed: %v", err)
	}
	defer conn.Close()

	ka := startSSHKeepAlive(conn.client, sshKeepAliveOptions{
		Interval:    25 * time.Millisecond,
		Timeout:     250 * time.Millisecond,
		SettleDelay: 10 * time.Millisecond,
	})
	select {
	case <-ka.Done():
	case <-time.After(2 * time.Second):
		ka.Stop()
		t.Fatal("expected initial settle rejection to degrade keepalive promptly")
	}
	if !ka.Degraded() {
		t.Fatal("expected keepalive to degrade when server rejects keepalive@openssh.com")
	}
	if seen.Load() != 1 {
		t.Fatalf("expected exactly 1 settle probe before degradation, got %d", seen.Load())
	}

	// Verify the live SSH session was NOT dropped by graceful degradation.
	sess, err := conn.client.NewSession()
	if err != nil {
		t.Fatalf("session must stay alive after keepalive degradation: %v", err)
	}
	defer sess.Close()
	out, err := sess.Output("echo ok")
	if err != nil {
		t.Fatalf("exec after keepalive degradation failed: %v", err)
	}
	if string(out) != "alive-ok\n" {
		t.Fatalf("unexpected output: %q", string(out))
	}
}

func TestSSHKeepAliveSSHModeZeroGoroutineLeakOnClose(t *testing.T) {
	port, _ := startKeepAliveTestSSHServer(t, true)
	t.Setenv("DOOPS_SSH_KEEPALIVE", "ssh")

	// Settle goroutine count before dialing.
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for i := 0; i < 4; i++ {
		conn, err := DialSSH(ctx, SshDialSpec{
			Host:          "127.0.0.1",
			Port:          port,
			Username:      "ops",
			StrictHostKey: "no",
		})
		if err != nil {
			t.Fatalf("dial %d failed: %v", i, err)
		}
		if len(conn.keepAlives) == 0 {
			conn.Close()
			t.Fatal("expected ssh keepalive handle in DOOPS_SSH_KEEPALIVE=ssh mode")
		}
		ka := conn.keepAlives[0]
		if err := conn.Close(); err != nil {
			t.Fatalf("close %d failed: %v", i, err)
		}
		select {
		case <-ka.Done():
		case <-time.After(2 * time.Second):
			t.Fatalf("keepalive goroutine did not exit on close (iter %d)", i)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+4 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("goroutine leak detected: base=%d after=%d", baseGoroutines, runtime.NumGoroutine())
}
