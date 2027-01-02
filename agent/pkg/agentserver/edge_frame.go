package agentserver

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Edge 隧道帧格式（docs/design/DOOPS_EDGE_TUNNEL.md §4.2）：
//
//	+--------+--------+---------------------+----------------+
//	| type   | flags  | conn_id (uint32 BE) | payload (0..N) |
//	| 1 byte | 1 byte | 4 bytes             | 变长           |
//	+--------+--------+---------------------+----------------+
//
// 一个 WebSocket 二进制消息承载且仅承载一帧。

const (
	defaultEdgeFrameBytes = 32 << 10
	maxEdgeFrameBytes     = 16 << 20
	edgeFrameHeaderBytes  = 6
	edgeOpenHeaderBytes   = 4
)

// edgeControlConnID 保留给隧道级控制帧（ROUTES / STATS），永不分配给数据连接。
const EdgeControlConnID uint32 = 0

func edgeFramePayloadBytes() int {
	return PositiveEnvInt("DOOPS_EDGE_FRAME_BYTES", defaultEdgeFrameBytes, maxEdgeFrameBytes)
}

type edgeFrameType uint8

const (
	EdgeFrameOpen     edgeFrameType = 0x01
	edgeFrameOpenAck  edgeFrameType = 0x02
	EdgeFrameData     edgeFrameType = 0x03
	EdgeFrameShutdown edgeFrameType = 0x04
	EdgeFrameClose    edgeFrameType = 0x05
	edgeFramePause    edgeFrameType = 0x06
	edgeFrameResume   edgeFrameType = 0x07
	EdgeFrameRoutes   edgeFrameType = 0x10
	EdgeFrameStats    edgeFrameType = 0x11
)

func (t edgeFrameType) String() string {
	switch t {
	case EdgeFrameOpen:
		return "OPEN"
	case edgeFrameOpenAck:
		return "OPEN_ACK"
	case EdgeFrameData:
		return "DATA"
	case EdgeFrameShutdown:
		return "SHUTDOWN"
	case EdgeFrameClose:
		return "CLOSE"
	case edgeFramePause:
		return "PAUSE"
	case edgeFrameResume:
		return "RESUME"
	case EdgeFrameRoutes:
		return "ROUTES"
	case EdgeFrameStats:
		return "STATS"
	}
	return fmt.Sprintf("UNKNOWN(0x%02x)", uint8(t))
}

type edgeCloseReason uint8

const (
	EdgeCloseNormal          edgeCloseReason = 0
	edgeCloseBackendRefused  edgeCloseReason = 1
	EdgeCloseBackendTimeout  edgeCloseReason = 2
	edgeCloseRouteForbidden  edgeCloseReason = 3
	edgeCloseQuotaExceeded   edgeCloseReason = 4
	EdgeCloseUpstreamFailure edgeCloseReason = 5
	edgeCloseTunnelOverload  edgeCloseReason = 6
)

func (r edgeCloseReason) String() string {
	switch r {
	case EdgeCloseNormal:
		return "normal"
	case edgeCloseBackendRefused:
		return "backend-refused"
	case EdgeCloseBackendTimeout:
		return "backend-timeout"
	case edgeCloseRouteForbidden:
		return "route-forbidden"
	case edgeCloseQuotaExceeded:
		return "quota-exceeded"
	case EdgeCloseUpstreamFailure:
		return "upstream-failure"
	case edgeCloseTunnelOverload:
		return "tunnel-overload"
	}
	return fmt.Sprintf("unknown(%d)", uint8(r))
}

var errEdgeFrameTruncated = errors.New("edge: frame shorter than 6-byte header")

type EdgeFrame struct {
	Type    edgeFrameType
	Flags   uint8
	ConnID  uint32
	Payload []byte
}

func (f EdgeFrame) appendTo(dst []byte) []byte {
	var header [edgeFrameHeaderBytes]byte
	header[0] = byte(f.Type)
	header[1] = f.Flags
	binary.BigEndian.PutUint32(header[2:], f.ConnID)
	dst = append(dst, header[:]...)
	return append(dst, f.Payload...)
}

func (f EdgeFrame) encode() ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	return f.appendTo(make([]byte, 0, edgeFrameHeaderBytes+len(f.Payload))), nil
}

// decodeEdgeFrame 解析一个 WebSocket 二进制消息。返回的 Payload 与 message 共享底层
// 数组，调用方在复用或释放 message 之前必须自行拷贝。
func decodeEdgeFrame(message []byte) (EdgeFrame, error) {
	if len(message) < edgeFrameHeaderBytes {
		return EdgeFrame{}, errEdgeFrameTruncated
	}
	frame := EdgeFrame{
		Type:   edgeFrameType(message[0]),
		Flags:  message[1],
		ConnID: binary.BigEndian.Uint32(message[2:edgeFrameHeaderBytes]),
	}
	if payload := message[edgeFrameHeaderBytes:]; len(payload) > 0 {
		frame.Payload = payload
	}
	if err := frame.validate(); err != nil {
		return EdgeFrame{}, err
	}
	return frame, nil
}

func (f EdgeFrame) validate() error {
	if f.Flags != 0 {
		return fmt.Errorf("edge: reserved flags must be zero, got 0x%02x", f.Flags)
	}
	if limit := edgeFramePayloadBytes(); len(f.Payload) > limit {
		return fmt.Errorf("edge: %s payload %d exceeds limit %d", f.Type, len(f.Payload), limit)
	}
	switch f.Type {
	case EdgeFrameOpen:
		if err := f.requireDataConnID(); err != nil {
			return err
		}
		if len(f.Payload) < edgeOpenHeaderBytes {
			return fmt.Errorf("edge: OPEN payload %d shorter than %d", len(f.Payload), edgeOpenHeaderBytes)
		}
	case EdgeFrameData:
		if err := f.requireDataConnID(); err != nil {
			return err
		}
		if len(f.Payload) == 0 {
			return errors.New("edge: DATA frame carries no payload")
		}
	case edgeFrameOpenAck, EdgeFrameShutdown, edgeFramePause, edgeFrameResume:
		if err := f.requireDataConnID(); err != nil {
			return err
		}
		if len(f.Payload) != 0 {
			return fmt.Errorf("edge: %s frame must carry no payload, got %d bytes", f.Type, len(f.Payload))
		}
	case EdgeFrameClose:
		if err := f.requireDataConnID(); err != nil {
			return err
		}
		if len(f.Payload) == 0 {
			return errors.New("edge: CLOSE frame missing reason code")
		}
	case EdgeFrameRoutes, EdgeFrameStats:
		if f.ConnID != EdgeControlConnID {
			return fmt.Errorf("edge: %s frame must use control conn_id 0, got %d", f.Type, f.ConnID)
		}
		if len(f.Payload) == 0 {
			return fmt.Errorf("edge: %s frame missing payload", f.Type)
		}
	default:
		return fmt.Errorf("edge: unknown frame type 0x%02x", uint8(f.Type))
	}
	return nil
}

func (f EdgeFrame) requireDataConnID() error {
	if f.ConnID == EdgeControlConnID {
		return fmt.Errorf("edge: %s frame requires a non-zero conn_id", f.Type)
	}
	return nil
}

// isPriority 的帧走调度器控制队列，抢在任意 DATA 之前。
// SHUTDOWN 不在其中：它必须排在本连接剩余 DATA 之后，否则等于先发 FIN。
func (f EdgeFrame) isPriority() bool {
	switch f.Type {
	case EdgeFrameOpen, edgeFrameOpenAck, EdgeFrameClose, edgeFramePause, edgeFrameResume, EdgeFrameRoutes, EdgeFrameStats:
		return true
	default:
		return false
	}
}

func EncodeEdgeOpenPayload(routeID int64, serverName string) ([]byte, error) {
	if routeID <= 0 || routeID > math.MaxUint32 {
		return nil, fmt.Errorf("edge: route id %d out of uint32 range", routeID)
	}
	name := strings.TrimSpace(serverName)
	if name == "" {
		return nil, errors.New("edge: OPEN requires a server name")
	}
	payload := make([]byte, edgeOpenHeaderBytes, edgeOpenHeaderBytes+len(name))
	binary.BigEndian.PutUint32(payload, uint32(routeID))
	return append(payload, name...), nil
}

func decodeEdgeOpenPayload(payload []byte) (int64, string, error) {
	if len(payload) < edgeOpenHeaderBytes {
		return 0, "", fmt.Errorf("edge: OPEN payload %d shorter than %d", len(payload), edgeOpenHeaderBytes)
	}
	routeID := int64(binary.BigEndian.Uint32(payload[:edgeOpenHeaderBytes]))
	if routeID == 0 {
		return 0, "", errors.New("edge: OPEN carries route id 0")
	}
	name := strings.TrimSpace(string(payload[edgeOpenHeaderBytes:]))
	if name == "" {
		return 0, "", errors.New("edge: OPEN carries an empty server name")
	}
	return routeID, name, nil
}

func encodeEdgeClosePayload(reason edgeCloseReason, detail string) []byte {
	trimmed := strings.TrimSpace(detail)
	return append([]byte{byte(reason)}, trimmed...)
}
