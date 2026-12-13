package l4edge

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/user/doops/tunnel-gateway/internal/hub"
	"github.com/user/doops/tunnel-gateway/internal/store"
	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

// Listener implements Mode A (L4 TLS-Passthrough compatible with doops-edge):
// parses optional PROXY protocol v1/v2 + TLS ClientHello SNI, matches against
// the atomic EdgeRouteSnapshot, opens a multiplexed stream with optimistic
// ClientHello delivery, and splices raw TCP bytes with half-close fidelity.
type Listener struct {
	Hub           *hub.Hub
	Store         store.Store
	ProxyProtocol bool
	HelloTimeout  time.Duration
	MaxConns      int
	MaxConnsPerIP int
	Logger        *slog.Logger

	mu       sync.Mutex
	total    int
	byClient map[string]int
}

func (l *Listener) Serve(ctx context.Context, ln net.Listener) error {
	if l.Logger == nil {
		l.Logger = slog.Default().With("component", "l4_edge")
	}
	if l.HelloTimeout <= 0 {
		l.HelloTimeout = 5 * time.Second
	}
	if l.MaxConns <= 0 {
		l.MaxConns = 4096
	}
	if l.MaxConnsPerIP <= 0 {
		l.MaxConnsPerIP = 64
	}
	l.byClient = make(map[string]int)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(30 * time.Second)
		}
		go l.handleConn(ctx, conn)
	}
}

func (l *Listener) acquireQuota(clientIP string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.MaxConns || l.byClient[clientIP] >= l.MaxConnsPerIP {
		return false
	}
	l.total++
	l.byClient[clientIP]++
	return true
}

func (l *Listener) releaseQuota(clientIP string) {
	l.mu.Lock()
	l.total--
	if l.total < 0 {
		l.total = 0
	}
	l.byClient[clientIP]--
	if l.byClient[clientIP] <= 0 {
		delete(l.byClient, clientIP)
	}
	l.mu.Unlock()
}

func (l *Listener) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(l.HelloTimeout))
	br := bufio.NewReaderSize(conn, defaultMaxHelloBytes)

	clientIP := remoteHostIP(conn.RemoteAddr())
	if l.ProxyProtocol {
		parsedIP, err := ReadProxyProtocolClientIP(br)
		if err != nil {
			return
		}
		clientIP = parsedIP
	}

	if !l.acquireQuota(clientIP) {
		return
	}
	defer l.releaseQuota(clientIP)

	// Read raw ClientHello bytes without consuming them from downstream forwarding.
	helloBuf := make([]byte, 0, 1024)
	tmp := make([]byte, 1024)
	var sni string
	for {
		n, err := br.Read(tmp)
		if n > 0 {
			helloBuf = append(helloBuf, tmp[:n]...)
			extracted, sniErr := ExtractTLSServerName(helloBuf, defaultMaxHelloBytes)
			if sniErr == nil {
				sni = extracted
				break
			}
			if !errors.Is(sniErr, ErrHelloIncomplete) || len(helloBuf) >= defaultMaxHelloBytes {
				return
			}
		}
		if err != nil {
			return
		}
	}
	_ = conn.SetReadDeadline(time.Time{})

	route, ok := l.Store.EdgeSnapshot().Match(sni)
	if !ok {
		return
	}
	entry := l.Hub.SelectLeastLoaded(route.TunnelID)
	if entry == nil {
		return
	}

	openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stream, err := entry.Session.OpenStream(openCtx, mux.OpenRequest{
		Target:  route.Backend,
		Mode:    "tls-passthrough",
		SNI:     sni,
		RouteID: route.ID,
	}, helloBuf)
	cancel()
	if err != nil {
		l.Logger.Debug("l4 edge open failed", "sni", sni, "tunnel_id", route.TunnelID, "error", err)
		return
	}
	defer stream.Close()

	type closeWriter interface{ CloseWrite() error }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stream, br)
		_ = stream.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, stream)
		if cw, ok := conn.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}

func remoteHostIP(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	h, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return h
}
