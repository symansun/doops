package agentserver

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
)

// maxTunnelBodyQueuedBytes bounds request body bytes waiting for a slow
// handler. Gateway sends 256 KiB frames, so this holds 256 frames.
const maxTunnelBodyQueuedBytes = 64 << 20

var (
	ErrTunnelBodyOverflow = errors.New("tunnel request body consumer is too slow; request aborted")
	ErrTunnelBodyClosed   = errors.New("tunnel request body closed")
)

// tunnelBody hands git/body and proxy/body frames to a request handler without
// letting that handler block the WebSocket read loop. The read loop only
// queues frames; one pump goroutine writes them into the pipe the handler reads.
// A stalled handler fails its own request instead of stopping ping/pong and
// every other request on the connection.
type TunnelBody struct {
	reader *io.PipeReader
	writer *io.PipeWriter
	frames chan []byte

	mu           sync.Mutex
	queued       int
	limit        int
	finished     bool // EOF received; no more frames accepted
	framesClosed bool
}

func newTunnelBody() *TunnelBody {
	return NewTunnelBodyWithLimit(maxTunnelBodyQueuedBytes)
}

func NewTunnelBodyWithLimit(limit int) *TunnelBody {
	reader, writer := io.Pipe()
	b := &TunnelBody{reader: reader, writer: writer, frames: make(chan []byte, 1024), limit: limit}
	go b.pump()
	return b
}

func (b *TunnelBody) Reader() io.ReadCloser { return b.reader }

func (b *TunnelBody) pump() {
	for data := range b.frames {
		_, err := b.writer.Write(data)
		b.mu.Lock()
		b.queued -= len(data)
		b.mu.Unlock()
		if err != nil {
			// The pipe is already closed (handler done or body aborted); stop
			// accepting frames without overwriting the error the reader sees.
			b.closeFrames()
			return
		}
	}
	_ = b.writer.Close()
}

func (b *TunnelBody) closeFrames() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.finished = true
	if !b.framesClosed {
		b.framesClosed = true
		close(b.frames)
	}
}

// Push queues one frame without blocking. It fails, and aborts the body, when
// the handler has fallen too far behind.
func (b *TunnelBody) Push(data []byte) error {
	b.mu.Lock()
	if b.finished || b.framesClosed {
		b.mu.Unlock()
		return ErrTunnelBodyClosed
	}
	if b.queued+len(data) > b.limit {
		b.mu.Unlock()
		b.Abort(ErrTunnelBodyOverflow)
		return ErrTunnelBodyOverflow
	}
	select {
	case b.frames <- data:
		b.queued += len(data)
		b.mu.Unlock()
		return nil
	default:
		b.mu.Unlock()
		b.Abort(ErrTunnelBodyOverflow)
		return ErrTunnelBodyOverflow
	}
}

// Finish marks EOF: queued frames are still delivered, then the reader sees io.EOF.
func (b *TunnelBody) Finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.finished || b.framesClosed {
		return
	}
	b.finished = true
	b.framesClosed = true
	close(b.frames)
}

// Abort discards queued frames and unblocks both the pump and the handler.
// A nil err ends the body cleanly (the handler reads io.EOF), matching a
// cancelled or finished request; a non-nil err is what the handler reads.
// Closing the writer also releases a pump blocked in Write.
func (b *TunnelBody) Abort(err error) {
	b.closeFrames()
	_ = b.writer.CloseWithError(err)
}

// pushTunnelBodyFrame decodes one body frame and queues it. It reports false
// when the request must be torn down (bad frame or overflow).
func pushTunnelBodyFrame(body *TunnelBody, dataB64 string, eof bool) bool {
	if dataB64 != "" {
		data, err := base64.StdEncoding.DecodeString(dataB64)
		if err != nil {
			body.Abort(err)
			return false
		}
		if err := body.Push(data); err != nil {
			return false
		}
	}
	if eof {
		body.Finish()
	}
	return true
}

type DoopsErrorResponse struct {
	Error      string `json:"error"`
	Code       string `json:"code"`
	AuthDomain string `json:"auth_domain,omitempty"`
	Message    string `json:"message"`
	NextAction string `json:"next_action,omitempty"`
}

func WriteDoopsError(w http.ResponseWriter, status int, challenge string, response DoopsErrorResponse) {
	if challenge != "" {
		w.Header().Set("WWW-Authenticate", challenge)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func WriteJSONHTTP(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(v)
}

const retiredInboundWSBody = `410 Gone: inbound /ws has been removed.
CLI clients must connect to /v1/rpc?cluster=&instance=
Agents must connect to /v1/agent/connect
Upgrade doops-cli; do not dial the agent directly.
`

func HandleRetiredInboundWS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusGone)
	_, _ = io.WriteString(w, retiredInboundWSBody)
}
