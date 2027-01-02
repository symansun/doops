package tunnelclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/user/doops/tunnel-gateway/pkg/guard"
	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

// Options configures an outbound Tunnel Agent client.
type Options struct {
	GatewayURL       string
	Token            string
	Conns            int
	Policy           *guard.Policy
	PortScanInterval time.Duration
	PortScanner      func(reserved map[uint16]struct{}) []mux.DetectedPort
	StaticPorts      []int
	Logger           *slog.Logger
}

// Client maintains N parallel outbound WebSocket tunnel connections to tunnel-gateway,
// automatically reconnects with exponential backoff, reports listening loopback ports,
// and forwards inbound streams to guard-approved local destinations with half-close fidelity.
type Client struct {
	gatewayURL       string
	policy           *guard.Policy
	conns            int
	portScanInterval time.Duration
	portScanner      func(reserved map[uint16]struct{}) []mux.DetectedPort
	staticPorts      []int
	logger           *slog.Logger

	tokenMu sync.RWMutex
	token   string

	mu        sync.RWMutex
	sessions  map[int]*mux.Session
	connected atomic.Int32
}

func New(opts Options) (*Client, error) {
	if strings.TrimSpace(opts.GatewayURL) == "" {
		return nil, errors.New("tunnelclient: gateway URL is required")
	}
	if strings.TrimSpace(opts.Token) == "" {
		return nil, errors.New("tunnelclient: agent token is required")
	}
	conns := opts.Conns
	if conns <= 0 {
		conns = 1
	}
	if conns > 8 {
		conns = 8
	}
	policy := opts.Policy
	if policy == nil {
		policy = guard.NewLoopbackPolicy(8900, 19000)
	}
	scanInterval := opts.PortScanInterval
	if scanInterval <= 0 {
		scanInterval = 3 * time.Second
	}
	scanner := opts.PortScanner
	if scanner == nil {
		scanner = guard.ScanListeningLoopbackPorts
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default().With("component", "tunnel_agent")
	}
	return &Client{
		gatewayURL:       strings.TrimRight(strings.TrimSpace(opts.GatewayURL), "/"),
		token:            strings.TrimSpace(opts.Token),
		policy:           policy,
		conns:            conns,
		portScanInterval: scanInterval,
		portScanner:      scanner,
		staticPorts:      append([]int(nil), opts.StaticPorts...),
		logger:           log,
		sessions:         make(map[int]*mux.Session),
	}, nil
}

func (c *Client) UpdateToken(newToken string) {
	trimmed := strings.TrimSpace(newToken)
	if trimmed == "" {
		return
	}
	c.tokenMu.Lock()
	c.token = trimmed
	c.tokenMu.Unlock()
}

func (c *Client) currentToken() string {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.token
}

func (c *Client) ConnectedCount() int {
	return int(c.connected.Load())
}

// Run blocks until ctx is canceled, maintaining c.conns outbound tunnel connections
// and publishing port-scan snapshots whenever detected listening ports change.
func (c *Client) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for i := 0; i < c.conns; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.runConnectionLoop(ctx, idx)
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		c.runPortReporter(ctx)
	}()

	<-ctx.Done()
	c.closeAllSessions()
	wg.Wait()
	return ctx.Err()
}

func (c *Client) closeAllSessions() {
	c.mu.Lock()
	all := make([]*mux.Session, 0, len(c.sessions))
	for _, s := range c.sessions {
		all = append(all, s)
	}
	c.sessions = make(map[int]*mux.Session)
	c.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

func (c *Client) wsConnectURL() (string, error) {
	u, err := url.Parse(c.gatewayURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported gateway scheme %q", u.Scheme)
	}
	if !strings.HasSuffix(u.Path, "/tunnel/ws") {
		u.Path = path.Join(u.Path, "/tunnel/ws")
	}
	return u.String(), nil
}

func (c *Client) runConnectionLoop(ctx context.Context, idx int) {
	backoff := 500 * time.Millisecond
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		err := c.connectAndServeOnce(ctx, idx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.logger.Warn("tunnel connection ended; reconnecting", "conn_idx", idx, "error", err, "backoff", backoff)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Client) connectAndServeOnce(ctx context.Context, idx int) error {
	targetURL, err := c.wsConnectURL()
	if err != nil {
		return err
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+c.currentToken())

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		Proxy:            http.ProxyFromEnvironment,
	}
	conn, resp, err := dialer.DialContext(ctx, targetURL, headers)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return fmt.Errorf("dial tunnel gateway HTTP %d: %w", resp.StatusCode, err)
		}
		return err
	}

	var sess *mux.Session
	sess = mux.NewSession(ctx, conn, mux.SessionOptions{
		Logger: c.logger.With("conn_idx", idx),
		Accept: func(streamCtx context.Context, st *mux.Stream, req mux.OpenRequest) (mux.CloseReason, error) {
			return c.handleInboundStream(streamCtx, sess, st, req)
		},
	})
	sess.Start()

	c.mu.Lock()
	c.sessions[idx] = sess
	c.mu.Unlock()
	c.connected.Add(1)

	// Push initial port snapshot immediately on connect.
	if ports := c.collectPorts(); len(ports) > 0 {
		_ = sess.SendPorts(ports)
	}

	sess.Wait()

	c.connected.Add(-1)
	c.mu.Lock()
	if c.sessions[idx] == sess {
		delete(c.sessions, idx)
	}
	c.mu.Unlock()
	return nil
}

func (c *Client) handleInboundStream(ctx context.Context, sess *mux.Session, st *mux.Stream, req mux.OpenRequest) (mux.CloseReason, error) {
	if err := c.policy.Validate(req.Target); err != nil {
		c.logger.Warn("blocked disallowed tunnel target", "target", req.Target, "error", err)
		return mux.CloseRouteForbidden, err
	}
	localConn, err := c.policy.Dial(ctx, req.Target)
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return mux.CloseBackendTimeout, err
		}
		return mux.CloseBackendRefused, err
	}
	if err := sess.SendOpenAck(st.ID()); err != nil {
		_ = localConn.Close()
		return mux.CloseUpstreamFailure, err
	}

	go spliceHalfClose(st, localConn)
	return mux.CloseNormal, nil
}

type closeWriter interface {
	CloseWrite() error
}

// spliceHalfClose copies bytes bidirectionally between a mux.Stream and a local TCP net.Conn,
// propagating half-close FIN cleanly in both directions so uploads and chunked HTTP terminate properly.
func spliceHalfClose(st *mux.Stream, local net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(local, st)
		if cw, ok := local.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()

	go func() {
		defer wg.Done()
		_, _ = io.Copy(st, local)
		_ = st.CloseWrite()
	}()

	wg.Wait()
	_ = local.Close()
	_ = st.Close()
}

func (c *Client) collectPorts() []mux.DetectedPort {
	reserved := c.policy.ReservedPorts()
	detected := c.portScanner(reserved)
	if len(c.staticPorts) == 0 {
		return detected
	}
	seen := make(map[int]struct{}, len(detected)+len(c.staticPorts))
	out := make([]mux.DetectedPort, 0, len(detected)+len(c.staticPorts))
	for _, p := range detected {
		seen[p.Port] = struct{}{}
		out = append(out, p)
	}
	for _, sp := range c.staticPorts {
		if sp <= 0 || sp > 65535 {
			continue
		}
		if _, blocked := reserved[uint16(sp)]; blocked {
			continue
		}
		if _, dup := seen[sp]; dup {
			continue
		}
		seen[sp] = struct{}{}
		out = append(out, mux.DetectedPort{
			Port:     sp,
			Protocol: "http",
			Address:  fmt.Sprintf("127.0.0.1:%d", sp),
		})
	}
	return out
}

func (c *Client) runPortReporter(ctx context.Context) {
	ticker := time.NewTicker(c.portScanInterval)
	defer ticker.Stop()
	var last []mux.DetectedPort
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current := c.collectPorts()
			if reflect.DeepEqual(current, last) {
				continue
			}
			last = current
			c.mu.RLock()
			var primary *mux.Session
			for _, s := range c.sessions {
				primary = s
				break
			}
			c.mu.RUnlock()
			if primary != nil {
				_ = primary.SendPorts(current)
			}
		}
	}
}
