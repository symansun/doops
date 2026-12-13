package mux

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

// Binary wire format (aligned with doops-edge 6-byte header):
//
//	+--------+--------+---------------------+----------------+
//	| type   | flags  | conn_id (uint32 BE) | payload (0..N) |
//	| 1 byte | 1 byte | 4 bytes             | variable       |
//	+--------+--------+---------------------+----------------+
//
// One WebSocket binary message carries exactly one frame. conn_id == 0 is
// reserved for tunnel-level control frames (ROUTES, STATS, PORTS, PING, PONG).
const (
	HeaderBytes          = 6
	ControlConnID uint32 = 0
	DefaultMaxChunk      = 32 << 10 // 32 KiB
	MaxFramePayload      = 2 << 20  // 2 MiB hard safety cap
)

type FrameType uint8

const (
	FrameOpen     FrameType = 0x01 // Gateway -> Agent: open stream to target
	FrameOpenAck  FrameType = 0x02 // Agent -> Gateway: target dial succeeded
	FrameData     FrameType = 0x03 // Bidirectional: raw stream bytes
	FrameShutdown FrameType = 0x04 // Bidirectional: half-close write side (FIN)
	FrameClose    FrameType = 0x05 // Bidirectional: hard close (RST / error)
	FramePause    FrameType = 0x06 // Bidirectional: pause DATA for conn_id
	FrameResume   FrameType = 0x07 // Bidirectional: resume DATA for conn_id
	FrameRoutes   FrameType = 0x10 // Gateway -> Agent: L4 route snapshot JSON (conn_id=0)
	FrameStats    FrameType = 0x11 // Agent -> Gateway: aggregated metrics JSON (conn_id=0)
	FramePorts    FrameType = 0x12 // Agent -> Gateway: listening loopback ports JSON (conn_id=0)
	FramePing     FrameType = 0x13 // Bidirectional: tunnel keepalive ping (conn_id=0)
	FramePong     FrameType = 0x14 // Bidirectional: tunnel keepalive pong (conn_id=0)
)

func (t FrameType) String() string {
	switch t {
	case FrameOpen:
		return "OPEN"
	case FrameOpenAck:
		return "OPEN_ACK"
	case FrameData:
		return "DATA"
	case FrameShutdown:
		return "SHUTDOWN"
	case FrameClose:
		return "CLOSE"
	case FramePause:
		return "PAUSE"
	case FrameResume:
		return "RESUME"
	case FrameRoutes:
		return "ROUTES"
	case FrameStats:
		return "STATS"
	case FramePorts:
		return "PORTS"
	case FramePing:
		return "PING"
	case FramePong:
		return "PONG"
	default:
		return fmt.Sprintf("UNKNOWN(0x%02x)", uint8(t))
	}
}

type CloseReason uint8

const (
	CloseNormal          CloseReason = 0
	CloseBackendRefused  CloseReason = 1
	CloseBackendTimeout  CloseReason = 2
	CloseRouteForbidden  CloseReason = 3
	CloseQuotaExceeded   CloseReason = 4
	CloseUpstreamFailure CloseReason = 5
	CloseTunnelOverload  CloseReason = 6
)

func (r CloseReason) String() string {
	switch r {
	case CloseNormal:
		return "normal"
	case CloseBackendRefused:
		return "backend-refused"
	case CloseBackendTimeout:
		return "backend-timeout"
	case CloseRouteForbidden:
		return "route-forbidden"
	case CloseQuotaExceeded:
		return "quota-exceeded"
	case CloseUpstreamFailure:
		return "upstream-failure"
	case CloseTunnelOverload:
		return "tunnel-overload"
	default:
		return fmt.Sprintf("unknown(%d)", uint8(r))
	}
}

var (
	ErrFrameTruncated = errors.New("mux: frame shorter than 6-byte header")
	ErrFrameTooLarge  = errors.New("mux: frame payload exceeds max size")
)

type Frame struct {
	Type    FrameType
	Flags   uint8
	ConnID  uint32
	Payload []byte
}

func EncodeFrame(f Frame) []byte {
	out := make([]byte, HeaderBytes+len(f.Payload))
	out[0] = byte(f.Type)
	out[1] = f.Flags
	binary.BigEndian.PutUint32(out[2:6], f.ConnID)
	copy(out[HeaderBytes:], f.Payload)
	return out
}

func DecodeFrame(raw []byte) (Frame, error) {
	if len(raw) < HeaderBytes {
		return Frame{}, ErrFrameTruncated
	}
	if len(raw)-HeaderBytes > MaxFramePayload {
		return Frame{}, fmt.Errorf("%w: %d", ErrFrameTooLarge, len(raw)-HeaderBytes)
	}
	payload := make([]byte, len(raw)-HeaderBytes)
	copy(payload, raw[HeaderBytes:])
	return Frame{
		Type:    FrameType(raw[0]),
		Flags:   raw[1],
		ConnID:  binary.BigEndian.Uint32(raw[2:6]),
		Payload: payload,
	}, nil
}

// OpenRequest is serialized as JSON in FrameOpen payloads.
type OpenRequest struct {
	Target  string `json:"target"`            // e.g. "127.0.0.1:8899" or "192.168.150.228:443"
	Mode    string `json:"mode,omitempty"`    // "http" (L7 preview) or "tls-passthrough" (L4 edge)
	SNI     string `json:"sni,omitempty"`     // optional SNI host for L4 audit
	RouteID string `json:"routeId,omitempty"` // optional route identifier
}

// DetectedPort describes a user-accessible listening port reported by an agent.
type DetectedPort struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol,omitempty"`
	Address  string `json:"address,omitempty"`
}

// PortsPayload is sent in FramePorts (conn_id=0) whenever listening ports change.
type PortsPayload struct {
	Ports []DetectedPort `json:"ports"`
}

func EncodeClosePayload(reason CloseReason, detail string) []byte {
	b := make([]byte, 1+len(detail))
	b[0] = byte(reason)
	copy(b[1:], detail)
	return b
}

func DecodeClosePayload(payload []byte) (CloseReason, string) {
	if len(payload) == 0 {
		return CloseNormal, ""
	}
	return CloseReason(payload[0]), string(payload[1:])
}

func EncodeJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
