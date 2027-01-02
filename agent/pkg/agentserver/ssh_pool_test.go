package agentserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type poolTestSSHServer struct {
	port      int
	connCount atomic.Int32
	mu        sync.Mutex
	conns     []*ssh.ServerConn
	closedCh  chan struct{}
}

func startPoolTestSSHServer(t *testing.T) *poolTestSSHServer {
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

	srv := &poolTestSSHServer{
		port:     ln.Addr().(*net.TCPAddr).Port,
		closedCh: make(chan struct{}, 32),
	}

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
				id := srv.connCount.Add(1)
				srv.mu.Lock()
				srv.conns = append(srv.conns, sconn)
				srv.mu.Unlock()
				defer func() {
					_ = sconn.Close()
					select {
					case srv.closedCh <- struct{}{}:
					default:
					}
				}()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, creqs, err := newCh.Accept()
					if err != nil {
						return
					}
					go func(ch ssh.Channel, creqs <-chan *ssh.Request, connID int32) {
						defer ch.Close()
						for r := range creqs {
							if r.Type == "exec" {
								_ = r.Reply(true, nil)
								_, _ = fmt.Fprintf(ch, "conn=%d\n", connID)
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								return
							}
							if r.WantReply {
								_ = r.Reply(false, nil)
							}
						}
					}(ch, creqs, id)
				}
			}(raw)
		}
	}()
	return srv
}

func (s *poolTestSSHServer) closeAllActive() {
	s.mu.Lock()
	conns := append([]*ssh.ServerConn(nil), s.conns...)
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func runPoolTestExec(t *testing.T, spec SshDialSpec) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out strings.Builder
	code, _, err := RunNativeSSHExec(ctx, spec, "id", func(evt NotificationEvent) {
		out.WriteString(evt.Data)
	}, nil)
	if err != nil || code != 0 {
		t.Fatalf("runNativeSSHExec failed: code=%d err=%v out=%q", code, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

func TestSSHPoolEnabledFlagDefaultsOff(t *testing.T) {
	if sshPoolEnabled(func(string) string { return "" }) {
		t.Fatal("DOOPS_SSH_POOL must default to off")
	}
	for _, off := range []string{"off", "0", "false", "no", "invalid"} {
		if sshPoolEnabled(func(string) string { return off }) {
			t.Fatalf("expected %q to keep pool disabled", off)
		}
	}
	for _, on := range []string{"on", "ON", "1", "true", "yes"} {
		if !sshPoolEnabled(func(string) string { return on }) {
			t.Fatalf("expected %q to enable pool", on)
		}
	}
}

func TestSSHPoolDefaultOffDialsFreshEachTime(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	t.Setenv("DOOPS_SSH_POOL", "off")
	pool := NewSSHConnPool(SshPoolConfig{})
	defer pool.Close()

	spec := SshDialSpec{
		Host:          "127.0.0.1",
		Port:          srv.port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sess-off",
		Cluster:       "dev",
		Instance:      "local",
		CredentialID:  "cred_001",
		VersionID:     "ver_001",
		Pool:          pool,
	}

	out1 := runPoolTestExec(t, spec)
	out2 := runPoolTestExec(t, spec)
	if out1 == out2 {
		t.Fatalf("expected distinct SSH connections when pool is off, got %q and %q", out1, out2)
	}
	if srv.connCount.Load() != 2 {
		t.Fatalf("expected 2 fresh dials, got %d", srv.connCount.Load())
	}
	if pool.Size() != 0 {
		t.Fatalf("expected 0 pooled entries when disabled, got %d", pool.Size())
	}
}

func TestSSHPoolOnReusesIdenticalTupleAndIsolatesScope(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	pool := NewSSHConnPool(SshPoolConfig{
		Enabled: func() bool { return true },
	})
	defer pool.Close()

	base := SshDialSpec{
		Host:          "127.0.0.1",
		Port:          srv.port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sess-a",
		Cluster:       "prod",
		Instance:      "node-1",
		CredentialID:  "cred_alpha",
		VersionID:     "ver_1",
		Pool:          pool,
	}

	// (b) Same 9-tuple within same session reuses idle connection.
	out1 := runPoolTestExec(t, base)
	out2 := runPoolTestExec(t, base)
	if out1 != out2 {
		t.Fatalf("expected idle connection reuse for identical tuple, got %q vs %q", out1, out2)
	}
	if srv.connCount.Load() != 1 || pool.reuseCount.Load() != 1 {
		t.Fatalf("expected connCount=1 reuseCount=1, got connCount=%d reuseCount=%d", srv.connCount.Load(), pool.reuseCount.Load())
	}

	// (c.1) Different session NEVER shares client.
	diffSession := base
	diffSession.SessionID = "sess-b"
	outDiffSess := runPoolTestExec(t, diffSession)
	if outDiffSess == out1 {
		t.Fatalf("different session must never share pooled SSH client: %q", outDiffSess)
	}

	// (c.2) Different credential version NEVER shares client.
	diffVer := base
	diffVer.VersionID = "ver_2"
	outDiffVer := runPoolTestExec(t, diffVer)
	if outDiffVer == out1 || outDiffVer == outDiffSess {
		t.Fatalf("different credential version must never share pooled SSH client: %q", outDiffVer)
	}

	// (c.3) Different jump chain digest produces a distinct pool key and never shares client.
	keyNoJump := computeSSHPoolKey(buildSSHPoolKeyInput(base))
	withJump := base
	withJump.JumpHops = []SshJumpHopSpec{{Host: "bastion.internal", Port: 22, Username: "jump", CredentialID: "cred_jump", VersionID: "v1"}}
	keyJumpA := computeSSHPoolKey(buildSSHPoolKeyInput(withJump))
	withJumpB := base
	withJumpB.JumpHops = []SshJumpHopSpec{{Host: "bastion2.internal", Port: 22, Username: "jump", CredentialID: "cred_jump", VersionID: "v1"}}
	keyJumpB := computeSSHPoolKey(buildSSHPoolKeyInput(withJumpB))
	if keyNoJump == keyJumpA || keyJumpA == keyJumpB {
		t.Fatalf("jumpChainDigest must isolate pool keys: none=%s jumpA=%s jumpB=%s", keyNoJump, keyJumpA, keyJumpB)
	}
	if srv.connCount.Load() != 3 {
		t.Fatalf("expected 3 total connections across isolated scopes, got %d", srv.connCount.Load())
	}
}

func TestSSHPoolEvictByCredentialImmediatelyClosesClient(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	pool := NewSSHConnPool(SshPoolConfig{
		Enabled: func() bool { return true },
	})
	defer pool.Close()

	spec := SshDialSpec{
		Host:          "127.0.0.1",
		Port:          srv.port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sess-evict",
		Cluster:       "prod",
		Instance:      "node-1",
		CredentialID:  "cred_revoke_me",
		VersionID:     "ver_1",
		Pool:          pool,
	}

	out1 := runPoolTestExec(t, spec)
	if pool.Size() != 1 {
		t.Fatalf("expected 1 idle pooled entry, got %d", pool.Size())
	}

	// (d) Evict by credential_id immediately removes and closes the pooled connection.
	evicted := pool.Evict(sshPoolEvictFilter{CredentialID: "cred_revoke_me"})
	if evicted != 1 {
		t.Fatalf("expected 1 evicted entry, got %d", evicted)
	}
	if pool.Size() != 0 {
		t.Fatalf("expected empty pool after eviction, got %d", pool.Size())
	}
	select {
	case <-srv.closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected evicted SSH connection to close promptly on server side")
	}

	// Subsequent exec must dial a brand new connection.
	out2 := runPoolTestExec(t, spec)
	if out2 == out1 {
		t.Fatalf("expected fresh dial after eviction, got same connection %q", out2)
	}
	if srv.connCount.Load() != 2 {
		t.Fatalf("expected 2 total dials, got %d", srv.connCount.Load())
	}
}

func TestSSHPoolBrokenClientTransparentlyFallsBackToRedial(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	pool := NewSSHConnPool(SshPoolConfig{
		Enabled: func() bool { return true },
	})
	defer pool.Close()

	spec := SshDialSpec{
		Host:          "127.0.0.1",
		Port:          srv.port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sess-broken",
		Cluster:       "prod",
		Instance:      "node-1",
		CredentialID:  "cred_broken",
		VersionID:     "ver_1",
		Pool:          pool,
	}

	out1 := runPoolTestExec(t, spec)
	if pool.Size() != 1 {
		t.Fatalf("expected 1 idle entry, got %d", pool.Size())
	}

	// Forcibly kill server-side SSH connection while it sits idle in the pool.
	srv.closeAllActive()
	select {
	case <-srv.closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server conn close")
	}
	// Give client TCP transport a brief moment to observe FIN/EOF.
	time.Sleep(40 * time.Millisecond)

	// (e) Next exec should transparently evict the dead pooled conn and redial.
	out2 := runPoolTestExec(t, spec)
	if out2 == out1 {
		t.Fatalf("expected redialed connection after server dropped idle conn, got %q", out2)
	}
	if pool.brokenEvictions.Load() != 1 {
		t.Fatalf("expected brokenEvictions=1, got %d", pool.brokenEvictions.Load())
	}
	if srv.connCount.Load() != 2 {
		t.Fatalf("expected 2 total server connections, got %d", srv.connCount.Load())
	}
}

func TestSSHPoolInFlightEvictionPreventsRepooling(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	pool := NewSSHConnPool(SshPoolConfig{
		Enabled: func() bool { return true },
	})
	defer pool.Close()

	spec := SshDialSpec{
		Host:          "127.0.0.1",
		Port:          srv.port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sess-inflight",
		CredentialID:  "cred_inflight",
		VersionID:     "ver_1",
		Pool:          pool,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, sess, _, release, err := pool.OpenSession(ctx, spec)
	if err != nil {
		t.Fatalf("OpenSession failed: %v", err)
	}
	_ = sess.Close()

	// Evict while the connection is checked out.
	pool.Evict(sshPoolEvictFilter{CredentialID: "cred_inflight"})
	release(true)

	if pool.Size() != 0 {
		t.Fatalf("connection checked out before matching eviction must be closed, not re-pooled; size=%d", pool.Size())
	}
}

func TestSSHPoolIdleReaperAndCapacityCaps(t *testing.T) {
	srv := startPoolTestSSHServer(t)
	var nowMu sync.Mutex
	cur := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	pool := NewSSHConnPool(SshPoolConfig{
		IdleTTL:       100 * time.Millisecond,
		ReapInterval:  25 * time.Millisecond,
		MaxPerSession: 2,
		MaxTotal:      3,
		Enabled:       func() bool { return true },
		Now: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return cur
		},
	})
	defer pool.Close()

	for i := 0; i < 3; i++ {
		runPoolTestExec(t, SshDialSpec{
			Host:          "127.0.0.1",
			Port:          srv.port,
			Username:      "ops",
			StrictHostKey: "no",
			SessionID:     "sess-cap",
			CredentialID:  fmt.Sprintf("cred_%d", i),
			VersionID:     "v1",
			Pool:          pool,
		})
	}
	if pool.Size() != 2 {
		t.Fatalf("expected MaxPerSession=2 to cap idle entries, got %d", pool.Size())
	}

	// Advance fake clock past IdleTTL and verify reaper cleans up all idle entries.
	nowMu.Lock()
	cur = cur.Add(200 * time.Millisecond)
	nowMu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for pool.Size() > 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if pool.Size() != 0 {
		t.Fatalf("expected idle reaper to evict expired entries, remaining=%d", pool.Size())
	}
}

func TestSSHPoolEntryStoresZeroSecrets(t *testing.T) {
	typ := reflect.TypeOf(sshPoolEntry{})
	forbidden := []string{"password", "private", "passphrase", "secret", "handle", "token"}
	for i := 0; i < typ.NumField(); i++ {
		name := strings.ToLower(typ.Field(i).Name)
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				t.Fatalf("sshPoolEntry must never store secret field %q", typ.Field(i).Name)
			}
		}
	}
	// Ensure io.EOF reference isn't unused if server closes cleanly.
	_ = io.EOF
}
