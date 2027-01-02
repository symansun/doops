package l4edge

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

var proxyV2Sig = []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A}

// ReadProxyProtocolClientIP parses a mandatory PROXY protocol v1 or v2 header
// from r and returns the real client IP string (never falling back silently).
func ReadProxyProtocolClientIP(r *bufio.Reader) (string, error) {
	peek, err := r.Peek(12)
	if err != nil {
		return "", fmt.Errorf("l4edge: read proxy protocol header: %w", err)
	}
	if bytes.Equal(peek, proxyV2Sig) {
		return readProxyV2(r)
	}
	if bytes.HasPrefix(peek, []byte("PROXY ")) {
		return readProxyV1(r)
	}
	return "", errors.New("l4edge: missing PROXY protocol v1/v2 signature")
}

func readProxyV1(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("l4edge: read PROXY v1 line: %w", err)
	}
	if !strings.HasSuffix(line, "\r\n") || len(line) > 107 {
		return "", errors.New("l4edge: malformed PROXY v1 header")
	}
	parts := strings.Split(strings.TrimSuffix(line, "\r\n"), " ")
	if len(parts) < 2 || parts[0] != "PROXY" {
		return "", errors.New("l4edge: malformed PROXY v1 fields")
	}
	if parts[1] == "UNKNOWN" {
		return "unknown", nil
	}
	if len(parts) != 6 {
		return "", errors.New("l4edge: invalid PROXY v1 tuple")
	}
	ip := net.ParseIP(parts[2])
	if ip == nil {
		return "", fmt.Errorf("l4edge: invalid PROXY v1 source ip %q", parts[2])
	}
	return ip.String(), nil
}

func readProxyV2(r *bufio.Reader) (string, error) {
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return "", fmt.Errorf("l4edge: read PROXY v2 header: %w", err)
	}
	verCmd := hdr[12]
	if verCmd>>4 != 0x2 {
		return "", errors.New("l4edge: invalid PROXY v2 version")
	}
	famProto := hdr[13]
	addrLen := int(binary.BigEndian.Uint16(hdr[14:16]))
	if addrLen > 2048 {
		return "", errors.New("l4edge: PROXY v2 header too large")
	}
	payload := make([]byte, addrLen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return "", fmt.Errorf("l4edge: read PROXY v2 payload: %w", err)
	}
	if verCmd&0x0F == 0x0 {
		// LOCAL command
		return "local", nil
	}
	switch famProto >> 4 {
	case 0x1: // AF_INET
		if len(payload) < 12 {
			return "", errors.New("l4edge: truncated PROXY v2 IPv4 addresses")
		}
		return net.IP(payload[0:4]).String(), nil
	case 0x2: // AF_INET6
		if len(payload) < 36 {
			return "", errors.New("l4edge: truncated PROXY v2 IPv6 addresses")
		}
		return net.IP(payload[0:16]).String(), nil
	default:
		return "unknown", nil
	}
}
