package l4edge

import (
	"errors"
	"fmt"
	"strings"
)

const (
	tlsRecordHeaderBytes    = 5
	tlsRecordHandshake      = 0x16
	tlsVersionMajor         = 0x03
	tlsHandshakeClientHello = 0x01
	tlsHandshakeHeaderBytes = 4
	tlsExtensionServerName  = 0x0000
	tlsServerNameHostName   = 0x00
	tlsHelloVersionBytes    = 2
	tlsHelloRandomBytes     = 32
	defaultMaxHelloBytes    = 4096
)

var (
	ErrHelloIncomplete   = errors.New("l4edge: tls client hello incomplete")
	ErrHelloNoServerName = errors.New("l4edge: client hello has no server_name extension")
)

type cursor struct {
	buf []byte
	pos int
}

func (c *cursor) remaining() int { return len(c.buf) - c.pos }

func (c *cursor) take(n int) ([]byte, bool) {
	if n < 0 || c.remaining() < n {
		return nil, false
	}
	out := c.buf[c.pos : c.pos+n]
	c.pos += n
	return out, true
}

func (c *cursor) uint8() (uint8, bool) {
	b, ok := c.take(1)
	if !ok {
		return 0, false
	}
	return b[0], true
}

func (c *cursor) uint16() (uint16, bool) {
	b, ok := c.take(2)
	if !ok {
		return 0, false
	}
	return uint16(b[0])<<8 | uint16(b[1]), true
}

func (c *cursor) takeVector8() ([]byte, bool) {
	n, ok := c.uint8()
	if !ok {
		return nil, false
	}
	return c.take(int(n))
}

func (c *cursor) takeVector16() ([]byte, bool) {
	n, ok := c.uint16()
	if !ok {
		return nil, false
	}
	return c.take(int(n))
}

// ExtractTLSServerName extracts the SNI hostname from raw ClientHello bytes
// (supporting fragmented TLS handshake records) without importing crypto/tls.
func ExtractTLSServerName(buffered []byte, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxHelloBytes
	}
	msg, err := assembleClientHello(buffered, maxBytes)
	if err != nil {
		return "", err
	}
	return parseClientHelloSNI(msg)
}

func assembleClientHello(buffered []byte, maxBytes int) ([]byte, error) {
	c := cursor{buf: buffered}
	var body []byte
	msgLen := -1
	for {
		if msgLen >= 0 && len(body) >= tlsHandshakeHeaderBytes+msgLen {
			return body[:tlsHandshakeHeaderBytes+msgLen], nil
		}
		hdr, ok := c.take(tlsRecordHeaderBytes)
		if !ok {
			return nil, ErrHelloIncomplete
		}
		if hdr[0] != tlsRecordHandshake {
			return nil, fmt.Errorf("l4edge: not a tls handshake record (0x%02x)", hdr[0])
		}
		if hdr[1] != tlsVersionMajor {
			return nil, fmt.Errorf("l4edge: unsupported tls record version 0x%02x%02x", hdr[1], hdr[2])
		}
		recLen := int(hdr[3])<<8 | int(hdr[4])
		if recLen == 0 {
			return nil, errors.New("l4edge: empty tls handshake record")
		}
		frag, ok := c.take(recLen)
		if !ok {
			return nil, ErrHelloIncomplete
		}
		body = append(body, frag...)
		if msgLen >= 0 || len(body) < tlsHandshakeHeaderBytes {
			continue
		}
		if body[0] != tlsHandshakeClientHello {
			return nil, fmt.Errorf("l4edge: first handshake message is not ClientHello (0x%02x)", body[0])
		}
		msgLen = int(body[1])<<16 | int(body[2])<<8 | int(body[3])
		if tlsHandshakeHeaderBytes+msgLen > maxBytes {
			return nil, fmt.Errorf("l4edge: client hello exceeds limit %d", maxBytes)
		}
	}
}

func parseClientHelloSNI(message []byte) (string, error) {
	c := cursor{buf: message}
	if _, ok := c.take(tlsHandshakeHeaderBytes + tlsHelloVersionBytes + tlsHelloRandomBytes); !ok {
		return "", errors.New("l4edge: truncated client hello header")
	}
	if _, ok := c.takeVector8(); !ok {
		return "", errors.New("l4edge: truncated session id")
	}
	if _, ok := c.takeVector16(); !ok {
		return "", errors.New("l4edge: truncated cipher suites")
	}
	if _, ok := c.takeVector8(); !ok {
		return "", errors.New("l4edge: truncated compression methods")
	}
	exts, ok := c.takeVector16()
	if !ok {
		return "", ErrHelloNoServerName
	}
	ec := cursor{buf: exts}
	for ec.remaining() > 0 {
		extType, ok := ec.uint16()
		if !ok {
			return "", errors.New("l4edge: truncated extension type")
		}
		extBody, ok := ec.takeVector16()
		if !ok {
			return "", errors.New("l4edge: truncated extension body")
		}
		if extType == tlsExtensionServerName {
			return parseSNIExtension(extBody)
		}
	}
	return "", ErrHelloNoServerName
}

func parseSNIExtension(body []byte) (string, error) {
	c := cursor{buf: body}
	list, ok := c.takeVector16()
	if !ok {
		return "", errors.New("l4edge: truncated server_name list")
	}
	lc := cursor{buf: list}
	for lc.remaining() > 0 {
		nameType, ok := lc.uint8()
		if !ok {
			return "", errors.New("l4edge: truncated server_name type")
		}
		rawName, ok := lc.takeVector16()
		if !ok {
			return "", errors.New("l4edge: truncated server_name value")
		}
		if nameType != tlsServerNameHostName {
			continue
		}
		host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(string(rawName))), ".")
		if host == "" {
			return "", errors.New("l4edge: empty host_name in SNI")
		}
		return host, nil
	}
	return "", ErrHelloNoServerName
}
