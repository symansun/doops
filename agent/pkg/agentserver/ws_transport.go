package agentserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/gorilla/websocket"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var Upgrader = websocket.Upgrader{
	CheckOrigin: CheckWebSocketOrigin,
}

// checkWebSocketOrigin decides whether a cross-origin WebSocket upgrade is
// allowed. Non-browser clients (CLI/SDK) typically send no Origin header and
// are always allowed. Browser clients are validated against the request host
// and an optional allowlist (DOOPS_ALLOWED_WS_ORIGINS, comma-separated). A
// fully permissive mode (the old behaviour) can be re-enabled for development
// via DOOPS_ALLOW_ALL_WS_ORIGINS=1.
func CheckWebSocketOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// No Origin header: not a browser-enforced request (CLI/SDK/agent).
		return true
	}
	if strings.TrimSpace(os.Getenv("DOOPS_ALLOW_ALL_WS_ORIGINS")) == "1" {
		return true
	}
	originURL, err := url.Parse(origin)
	if err != nil || originURL.Host == "" {
		return false
	}
	if originURL.Scheme != "http" && originURL.Scheme != "https" {
		return false
	}
	// Same origin means the same host AND port. Comparing only the hostname
	// would let any page on another port of the same host open the socket.
	// When the server itself terminates TLS, reject plain http:// origins.
	if (r.TLS == nil || strings.EqualFold(originURL.Scheme, "https")) && sameWebSocketOrigin(originURL, r.Host) {
		return true
	}
	for _, allowed := range strings.Split(os.Getenv("DOOPS_ALLOWED_WS_ORIGINS"), ",") {
		if allowedWebSocketOrigin(strings.TrimSpace(allowed), originURL) {
			return true
		}
	}
	return false
}

// sameWebSocketOrigin compares scheme-independent host and effective port. The
// scheme is deliberately not compared: TLS usually terminates in front of the
// Gateway, so the request scheme seen here is not the browser's. Cross-port
// origins are rejected; list them explicitly when a deployment needs them.
func sameWebSocketOrigin(origin *url.URL, requestHost string) bool {
	host, port, ok := originHostPort(origin)
	if !ok {
		return false
	}
	requestName, requestPort := splitHostPortDefault(requestHost, defaultPort(origin.Scheme))
	return strings.EqualFold(host, requestName) && port == requestPort
}

// allowedWebSocketOrigin accepts either a full origin ("https://console:8443")
// or the legacy bare host[:port] form, which means the https default port.
func allowedWebSocketOrigin(allowed string, origin *url.URL) bool {
	allowed = strings.TrimSpace(allowed)
	if allowed == "" {
		return false
	}
	if strings.Contains(allowed, "://") {
		parsed, err := url.Parse(allowed)
		if err != nil || parsed.Host == "" {
			return false
		}
		host, port, ok := originHostPort(parsed)
		if !ok || !strings.EqualFold(parsed.Scheme, origin.Scheme) {
			return false
		}
		originName, originPort, ok := originHostPort(origin)
		return ok && strings.EqualFold(host, originName) && port == originPort
	}
	host, port := splitHostPortDefault(allowed, defaultPort("https"))
	originName, originPort, ok := originHostPort(origin)
	return ok && strings.EqualFold(host, originName) && port == originPort
}

func originHostPort(origin *url.URL) (string, string, bool) {
	if origin == nil || origin.Hostname() == "" {
		return "", "", false
	}
	port := origin.Port()
	if port == "" {
		port = defaultPort(origin.Scheme)
	}
	return origin.Hostname(), port, true
}

func splitHostPortDefault(hostport, fallbackPort string) (string, string) {
	if host, port, err := net.SplitHostPort(hostport); err == nil {
		return host, port
	}
	return strings.Trim(hostport, "[]"), fallbackPort
}

func defaultPort(scheme string) string {
	if strings.EqualFold(scheme, "https") {
		return "443"
	}
	return "80"
}

const (
	agentWSPingInterval     = 5 * time.Second
	agentWSPingWriteTimeout = 3 * time.Second
	AgentWSDataWriteTimeout = 60 * time.Second
)

// agentTunnelReadTimeout is the Agent-side read deadline on one Gateway tunnel.
// It comes from DOOPS_TUNNEL_READ_TIMEOUT through the timeout table, which is
// resolved and range-checked once at startup; the Agent pongs (refreshing the
// lease) before this deadline, and exceeding it ends the tunnel and terminates
// that connection's in-flight calls.
//
// D43 kept this separate from DOOPS_AGENT_LEASE: the lease drives ping cadence,
// heartbeat flush, liveness and the reaper, while this bounds silence on one
// socket. The table only asks that the deadline never be shorter than the lease,
// which is the one ordering a healthy tunnel needs.
func AgentTunnelReadTimeout() time.Duration {
	return tunnelReadTimeout()
}

// edgeWSReadTimeout bounds silence from the peer on one Edge websocket. It is
// its own table row (DOOPS_EDGE_WS_READ_TIMEOUT), not a second reading of
// DOOPS_TUNNEL_READ_TIMEOUT: this deadline belongs to the Edge side of the
// transport, whose sessions ping every agentWSPingInterval (5s), while the
// tunnel deadline belongs to the Agent side and is tied to DOOPS_AGENT_LEASE.
// Merging the two would stretch Edge dead-peer detection from 20s to the lease
// value and couple two processes' budgets.
func EdgeWSReadTimeout() time.Duration {
	return Timeouts.EdgeWSReadTimeout
}

type websocketControlWriter interface {
	WriteControl(messageType int, data []byte, deadline time.Time) error
	Close() error
}

type websocketDataWriter interface {
	SetWriteDeadline(deadline time.Time) error
	NextWriter(messageType int) (io.WriteCloser, error)
	Close() error
}

type websocketBinaryWriter = websocketDataWriter

type WebsocketDataWriteState struct {
	sequence atomic.Uint64
}

func (s *WebsocketDataWriteState) begin() {
	s.sequence.Add(1)
}

func (s *WebsocketDataWriteState) end() {
	s.sequence.Add(1)
}

func (s *WebsocketDataWriteState) overlaps(start uint64) bool {
	end := s.sequence.Load()
	return start%2 == 1 || end%2 == 1 || start != end
}

func WriteHeartbeatControl(conn websocketControlWriter, dataWriteState *WebsocketDataWriteState, messageType int, payload []byte, timeout time.Duration) bool {
	writeSequence := dataWriteState.sequence.Load()
	if err := conn.WriteControl(messageType, payload, time.Now().Add(timeout)); err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) &&
			netErr.Timeout() &&
			netErr.Temporary() &&
			dataWriteState.overlaps(writeSequence) {
			return true
		}
		_ = conn.Close()
		return false
	}
	return true
}

func WriteHeartbeatPing(conn websocketControlWriter, dataWriteState *WebsocketDataWriteState, payload []byte, timeout time.Duration) bool {
	return WriteHeartbeatControl(conn, dataWriteState, websocket.PingMessage, payload, timeout)
}

// websocketWriteChunkBytes bounds how much of one message is written before
// the stall deadline is extended. A slow link keeps the tunnel as long as bytes
// keep moving; only a link that makes no progress for the timeout is closed.
const websocketWriteChunkBytes = 32 << 10

func writeWebSocketBinary(conn websocketBinaryWriter, writeMu *sync.Mutex, dataWriteState *WebsocketDataWriteState, payload []byte, timeout time.Duration) error {
	return writeWebSocketMessage(conn, writeMu, dataWriteState, websocket.BinaryMessage, payload, timeout)
}

func WriteWebSocketJSON(conn websocketDataWriter, writeMu *sync.Mutex, dataWriteState *WebsocketDataWriteState, value interface{}, timeout time.Duration) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeWebSocketMessage(conn, writeMu, dataWriteState, websocket.TextMessage, payload, timeout)
}

// writeWebSocketMessage writes one message in chunks with a stall deadline:
// each chunk gets a fresh deadline, so total duration scales with link speed
// instead of failing every message that takes longer than timeout.
func writeWebSocketMessage(conn websocketDataWriter, writeMu *sync.Mutex, dataWriteState *WebsocketDataWriteState, messageType int, payload []byte, timeout time.Duration) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	dataWriteState.begin()
	defer dataWriteState.end()
	fail := func(err error) error {
		_ = conn.Close()
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return fail(err)
	}
	writer, err := conn.NextWriter(messageType)
	if err != nil {
		return fail(err)
	}
	for len(payload) > 0 {
		n := len(payload)
		if n > websocketWriteChunkBytes {
			n = websocketWriteChunkBytes
		}
		if _, err := writer.Write(payload[:n]); err != nil {
			return fail(err)
		}
		payload = payload[n:]
		if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return fail(err)
		}
	}
	if err := writer.Close(); err != nil {
		return fail(err)
	}
	if err := conn.SetWriteDeadline(time.Time{}); err != nil {
		return fail(err)
	}
	return nil
}

func ReadWebSocketMessage(conn *websocket.Conn, onProgress func()) (int, []byte, error) {
	messageType, reader, err := conn.NextReader()
	if err != nil {
		return 0, nil, err
	}
	var message bytes.Buffer
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := reader.Read(buffer)
		if n > 0 {
			_, _ = message.Write(buffer[:n])
			if onProgress != nil {
				onProgress()
			}
		}
		if readErr == io.EOF {
			return messageType, message.Bytes(), nil
		}
		if readErr != nil {
			return 0, nil, readErr
		}
	}
}
